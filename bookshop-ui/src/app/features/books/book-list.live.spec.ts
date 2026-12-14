import { signal } from '@angular/core';
import { TestBed } from '@angular/core/testing';
import { Observable, Subject, of } from 'rxjs';
import { Mock, afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { Api } from '../../core/api/api';
import { Book, Page } from '../../core/api/types';
import { PushService } from '../../core/push/push.service';
import { PushTopic } from '../../core/push/push.types';
import { BOOK_REFETCH_DEBOUNCE_MS, BooksService } from '../../core/services/books.service';
import { toQuery } from './book-list.page';

function book(id: number, libraryId = 1): Book {
  return { id, libraryId } as unknown as Book;
}

function page(...content: Book[]): Page<Book> {
  return { content, totalElements: content.length, number: 2, size: 40 } as Page<Book>;
}

describe('Books list live updates (A120)', () => {
  const connected = signal(true);
  const reconnected$ = new Subject<void>();
  const topics = new Map<string, Subject<unknown>>();
  const unsubscribed: string[] = [];
  let get: Mock<(url: string, q?: Record<string, unknown>) => Observable<Page<Book>>>;
  let service: BooksService;

  const emit = (topic: string, payload: unknown) => topics.get(topic)?.next(payload);
  const tick = (ms = BOOK_REFETCH_DEBOUNCE_MS) => vi.advanceTimersByTime(ms);

  beforeEach(() => {
    vi.useFakeTimers();
    connected.set(true);
    topics.clear();
    unsubscribed.length = 0;
    get = vi.fn(() => of(page(book(1), book(2))));
    TestBed.configureTestingModule({
      providers: [
        { provide: Api, useValue: { get } },
        {
          provide: PushService,
          useValue: {
            connected,
            reconnected$,
            on: (topic: string) =>
              new Observable((subscriber) => {
                const subject = topics.get(topic) ?? new Subject<unknown>();
                topics.set(topic, subject);
                const sub = subject.subscribe(subscriber);
                return () => {
                  unsubscribed.push(topic);
                  sub.unsubscribe();
                };
              }),
          },
        },
      ],
    });
    service = TestBed.inject(BooksService);
  });

  afterEach(() => vi.useRealTimers());

  const query = () =>
    toQuery({ page: '2', libraryId: '1', readStatus: 'UNREAD', sort: 'addedAt,desc' });

  it('refetches the same query once, debounced, on a book-add', () => {
    const seen: (Page<Book> | null)[] = [];
    const sub = service.watchList(query()).subscribe((p) => seen.push(p));
    expect(get).toHaveBeenCalledTimes(1);

    emit(PushTopic.BookAdd, { books: [{ id: 9, libraryId: 1 }] });
    expect(get).toHaveBeenCalledTimes(1);
    tick();
    expect(get).toHaveBeenCalledTimes(2);
    expect(get.mock.calls[1]).toEqual(get.mock.calls[0]);
    expect(get.mock.calls[1][1]).toMatchObject({
      page: 2,
      readStatus: ['UNREAD'],
      sort: 'addedAt,desc',
    });
    expect(seen).toHaveLength(2);
    sub.unsubscribe();
  });

  it('folds a burst of events into one refetch', () => {
    const sub = service.watchList(query()).subscribe();
    for (let i = 0; i < 20; i++) {
      emit(PushTopic.BookAdd, { books: [{ id: 10 + i, libraryId: 1 }] });
      tick(100);
    }
    tick();
    expect(get).toHaveBeenCalledTimes(2);
    sub.unsubscribe();
  });

  it('refetches on books-remove', () => {
    const sub = service.watchList(query()).subscribe();
    emit(PushTopic.BooksRemove, { bookIds: [7], libraryId: 1 });
    tick();
    expect(get).toHaveBeenCalledTimes(2);
    sub.unsubscribe();
  });

  it('ignores events for other libraries and for books not on the page', () => {
    const sub = service.watchList(query()).subscribe();
    emit(PushTopic.BookAdd, { books: [{ id: 50, libraryId: 2 }] });
    emit(PushTopic.BookUpdate, { books: [{ id: 99, libraryId: 1 }] });
    emit(PushTopic.BookCoverUpdate, { bookId: 98 });
    tick();
    expect(get).toHaveBeenCalledTimes(1);

    emit(PushTopic.BookUpdate, { books: [{ id: 2, libraryId: 1 }] });
    tick();
    expect(get).toHaveBeenCalledTimes(2);
    emit(PushTopic.BookCoverUpdate, { bookId: 1 });
    tick();
    expect(get).toHaveBeenCalledTimes(3);
    sub.unsubscribe();
  });

  it('does not poll: nothing is fetched by time alone while disconnected', () => {
    connected.set(false);
    const sub = service.watchList(query()).subscribe();
    tick(60_000);
    expect(get).toHaveBeenCalledTimes(1);
    sub.unsubscribe();
  });

  it('refetches on reconnect', () => {
    const sub = service.watchList(query()).subscribe();
    reconnected$.next();
    tick();
    expect(get).toHaveBeenCalledTimes(2);
    sub.unsubscribe();
  });

  it('keeps the shown page when a refetch fails', () => {
    const seen: (Page<Book> | null)[] = [];
    const sub = service.watchList(query()).subscribe((p) => seen.push(p));
    get.mockImplementationOnce(() => new Observable((s) => s.error({ status: 500 })));
    emit(PushTopic.BooksRemove, { bookIds: [1] });
    tick();
    expect(seen).toHaveLength(1);
    sub.unsubscribe();
  });

  it('unsubscribes from every book topic on destroy and stops refetching', () => {
    const sub = service.watchList(query()).subscribe();
    sub.unsubscribe();
    expect(unsubscribed).toEqual(
      expect.arrayContaining([
        PushTopic.BookAdd,
        PushTopic.BookUpdate,
        PushTopic.BooksRemove,
        PushTopic.BookCoverUpdate,
      ]),
    );
    emit(PushTopic.BookAdd, { books: [{ id: 1, libraryId: 1 }] });
    reconnected$.next();
    tick();
    expect(get).toHaveBeenCalledTimes(1);
  });
});
