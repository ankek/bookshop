import { Injectable, inject } from '@angular/core';
import { Observable, EMPTY, merge, of } from 'rxjs';
import { catchError, debounceTime, filter, map, switchMap, tap } from 'rxjs/operators';

import { Api, ApiError } from '../api/api';
import { PushService } from '../push/push.service';
import { PushTopic } from '../push/push.types';
import { Book, BookQuery, MediaToken, Page, ReadStatus, ReadStatusResult } from '../api/types';

/** Quiet period that folds a burst of book events (a scan) into one refetch. */
export const BOOK_REFETCH_DEBOUNCE_MS = 400;

/** A book change pushed by the server, normalised from the four book topics. */
export interface BookEvent {
  kind: 'add' | 'update' | 'remove' | 'cover';
  /** Affected book ids. */
  ids: number[];
  /** Libraries touched, when the payload says (add carries it per book). */
  libraryIds: number[];
}

@Injectable({ providedIn: 'root' })
export class BooksService {
  private readonly api = inject(Api);
  private readonly push = inject(PushService);

  /** Book changes pushed on /queue/book-add, -update, books-remove and -cover-update (A120). */
  events(): Observable<BookEvent> {
    const added = (topic: string, kind: 'add' | 'update') =>
      this.push.on<{ books?: { id: number; libraryId?: number }[] }>(topic).pipe(
        map((p): BookEvent => ({
          kind,
          ids: (p.books ?? []).map((b) => b.id),
          libraryIds: (p.books ?? []).flatMap((b) => (b.libraryId == null ? [] : [b.libraryId])),
        })),
      );
    return merge(
      added(PushTopic.BookAdd, 'add'),
      added(PushTopic.BookUpdate, 'update'),
      this.push.on<{ bookIds?: number[]; libraryId?: number }>(PushTopic.BooksRemove).pipe(
        map((p): BookEvent => ({
          kind: 'remove',
          ids: p.bookIds ?? [],
          libraryIds: p.libraryId == null ? [] : [p.libraryId],
        })),
      ),
      this.push
        .on<{ bookId: number }>(PushTopic.BookCoverUpdate)
        .pipe(map((p): BookEvent => ({ kind: 'cover', ids: [p.bookId], libraryIds: [] }))),
    );
  }

  /**
   * Debounced signal that the library's books changed: any add or remove, or an
   * update/cover change for a book in `visibleIds()`; plus a reconnect, since
   * events were missed while the socket was down.
   */
  changes(
    visibleIds: () => ReadonlySet<number>,
    libraryIds: () => readonly number[] | undefined = () => undefined,
    debounceMs = BOOK_REFETCH_DEBOUNCE_MS,
  ): Observable<void> {
    return merge(
      this.events().pipe(
        filter((e) => {
          if (e.kind === 'update' || e.kind === 'cover') {
            const visible = visibleIds();
            return e.ids.some((id) => visible.has(id));
          }
          const scope = libraryIds();
          if (!scope?.length || e.libraryIds.length === 0) return true;
          return e.libraryIds.some((id) => scope.includes(id));
        }),
        map(() => undefined),
      ),
      this.push.reconnected$,
    ).pipe(debounceTime(debounceMs));
  }

  /**
   * One page of books that stays current: fetched at subscribe, then refetched
   * (same query, so filters, sort and page are kept) when `changes()` fires.
   * A newer refetch supersedes one still in flight; a failed refetch keeps the
   * page already shown. There is no polling: push is the only trigger (A125).
   */
  watchList(
    query: BookQuery,
    onError?: (error: ApiError) => void,
    debounceMs = BOOK_REFETCH_DEBOUNCE_MS,
  ): Observable<Page<Book> | null> {
    let visible: ReadonlySet<number> = new Set();
    const remember = tap((page: Page<Book>) => {
      visible = new Set(page.content.map((b) => b.id));
    });
    const initial = this.list(query).pipe(
      remember,
      catchError((error: ApiError) => {
        onError?.(error);
        return of(null);
      }),
    );
    const refetch = this.changes(
      () => visible,
      () => query.libraryId,
      debounceMs,
    ).pipe(
      switchMap(() =>
        this.list(query).pipe(
          remember,
          catchError(() => EMPTY),
        ),
      ),
    );
    return merge(initial, refetch);
  }

  list(query: BookQuery): Observable<Page<Book>> {
    return this.api.get<Page<Book>>('/books', query as Record<string, unknown>);
  }

  get(id: number): Observable<Book> {
    return this.api.get<Book>(`/books/${id}`);
  }

  /**
   * Deletion is deliberate, not incidental (§7.4): `deleteFiles` is always sent
   * explicitly so the caller cannot touch disk by forgetting a parameter.
   */
  remove(id: number, deleteFiles: boolean): Observable<void> {
    return this.api.delete<void>(`/books/${id}`, { deleteFiles });
  }

  coverToken(id: number): Observable<MediaToken> {
    return this.api.get<MediaToken>(`/books/${id}/cover-token`);
  }

  setReadStatus(bookId: number, status: ReadStatus): Observable<ReadStatusResult> {
    return this.api.put<ReadStatusResult>(`/books/${bookId}/read-status`, { status });
  }
}
