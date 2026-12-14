import { Injectable, inject } from '@angular/core';
import { Observable, merge } from 'rxjs';
import { debounceTime, filter, map } from 'rxjs/operators';

import { API_BASE, Api } from '../api/api';
import {
  BookCopiesResponse,
  BookCopy,
  DuplicateHideRequest,
  DuplicateHideResult,
  DuplicatePage,
  DuplicatePairsResult,
  DuplicateQuery,
} from '../api/duplicates.types';
import { LibraryHealth } from '../api/types';
import { PushService } from '../push/push.service';
import { PushTopic } from '../push/push.types';

/** Quiet period that folds a burst of hide/unhide frames into one refetch. */
export const DUPLICATES_REFETCH_DEBOUNCE_MS = 400;

/**
 * Duplicate review (`/libraries/{id}/duplicates`, `/books/{id}/copies|keeper`).
 * Stateless. Every list page is ZERO-based (A38).
 */
@Injectable({ providedIn: 'root' })
export class DuplicatesService {
  private readonly api = inject(Api);
  private readonly push = inject(PushService);

  list(libraryId: number, query: DuplicateQuery = {}): Observable<DuplicatePage> {
    return this.api.get<DuplicatePage>(`/libraries/${libraryId}/duplicates`, { ...query });
  }

  hide(libraryId: number, request: DuplicateHideRequest): Observable<DuplicateHideResult> {
    return this.api.post<DuplicateHideResult>(`/libraries/${libraryId}/duplicates/hide`, request);
  }

  unhide(libraryId: number, bookIds: number[]): Observable<DuplicateHideResult> {
    return this.api.post<DuplicateHideResult>(`/libraries/${libraryId}/duplicates/unhide`, {
      bookIds,
    });
  }

  dismiss(libraryId: number, bookIds: number[]): Observable<DuplicatePairsResult> {
    return this.api.post<DuplicatePairsResult>(`/libraries/${libraryId}/duplicates/dismiss`, {
      bookIds,
    });
  }

  undismiss(libraryId: number, bookIds: number[]): Observable<DuplicatePairsResult> {
    return this.api.post<DuplicatePairsResult>(`/libraries/${libraryId}/duplicates/undismiss`, {
      bookIds,
    });
  }

  /** Makes the hidden copy the keeper; `hiddenIds` of the result are the old keeper plus siblings. */
  setKeeper(copyId: number): Observable<DuplicateHideResult> {
    return this.api.post<DuplicateHideResult>(`/books/${copyId}/keeper`);
  }

  /** The hidden copies under a visible keeper (empty `items` when none). */
  copies(keeperId: number): Observable<BookCopy[]> {
    return this.api
      .get<BookCopiesResponse>(`/books/${keeperId}/copies`)
      .pipe(map((response) => response.items));
  }

  /** Download route of a hidden copy's file, served only with its live keeper (A46). */
  downloadUrl(copyId: number, fileId: number, keeperId: number): string {
    return `${API_BASE}${this.downloadPath(copyId, fileId, keeperId)}`;
  }

  /** Same route relative to the API base. */
  downloadPath(copyId: number, fileId: number, keeperId: number): string {
    return `/books/${copyId}/files/${fileId}/download?keeper=${keeperId}`;
  }

  /**
   * Debounced signal that a library's duplicate state changed: a hide or unhide
   * (books-remove / book-add), a keeper change, a health frame carrying new
   * duplicate counts, or a reconnect (frames were missed while down).
   */
  changes(
    libraryId: () => number | null,
    debounceMs = DUPLICATES_REFETCH_DEBOUNCE_MS,
  ): Observable<void> {
    const inLibrary = (id: number | undefined) => {
      const current = libraryId();
      return id == null || current == null || id === current;
    };
    return merge(
      this.push
        .on<{ libraryId?: number }>(PushTopic.BooksRemove)
        .pipe(filter((p) => inLibrary(p.libraryId))),
      this.push
        .on<{ books?: { libraryId?: number }[] }>(PushTopic.BookAdd)
        .pipe(
          filter(
            (p) =>
              (p.books ?? []).length === 0 || (p.books ?? []).some((b) => inLibrary(b.libraryId)),
          ),
        ),
      this.push
        .on<LibraryHealth>(PushTopic.LibraryHealth)
        .pipe(filter((p) => inLibrary(p.libraryId))),
      this.push.reconnected$,
    ).pipe(
      map(() => undefined),
      debounceTime(debounceMs),
    );
  }
}
