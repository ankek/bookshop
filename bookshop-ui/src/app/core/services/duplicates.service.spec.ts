import { TestBed } from '@angular/core/testing';
import { Subject, of } from 'rxjs';
import { Mock, afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { API_BASE, Api } from '../api/api';
import { PushService } from '../push/push.service';
import { PushTopic } from '../push/push.types';
import { DuplicatesService } from './duplicates.service';

describe('DuplicatesService', () => {
  let get: Mock<(path: string, params?: Record<string, unknown>) => unknown>;
  let post: Mock<(path: string, body?: unknown) => unknown>;
  let service: DuplicatesService;
  const topics = new Map<string, Subject<unknown>>();
  const reconnected$ = new Subject<void>();

  beforeEach(() => {
    vi.useFakeTimers();
    topics.clear();
    get = vi.fn(() => of({ items: [], page: 0, size: 25, total: 0 }));
    post = vi.fn(() => of({}));
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({
      providers: [
        { provide: Api, useValue: { get, post } },
        {
          provide: PushService,
          useValue: {
            reconnected$,
            on: (topic: string) => {
              if (!topics.has(topic)) topics.set(topic, new Subject());
              return topics.get(topic)!;
            },
          },
        },
      ],
    });
    service = TestBed.inject(DuplicatesService);
  });

  afterEach(() => vi.useRealTimers());

  it('list() passes the zero-based page and filters straight through', () => {
    service.list(3, { view: 'hidden', confidence: 'high', page: 0, size: 25 }).subscribe();
    expect(get).toHaveBeenCalledWith('/libraries/3/duplicates', {
      view: 'hidden',
      confidence: 'high',
      page: 0,
      size: 25,
    });
  });

  it('posts hide, unhide, dismiss and undismiss to the library routes', () => {
    service.hide(3, { groups: [{ keeperId: 1, bookIds: [2, 3] }] }).subscribe();
    service.unhide(3, [2]).subscribe();
    service.dismiss(3, [1, 2]).subscribe();
    service.undismiss(3, [1]).subscribe();
    expect(post.mock.calls).toEqual([
      ['/libraries/3/duplicates/hide', { groups: [{ keeperId: 1, bookIds: [2, 3] }] }],
      ['/libraries/3/duplicates/unhide', { bookIds: [2] }],
      ['/libraries/3/duplicates/dismiss', { bookIds: [1, 2] }],
      ['/libraries/3/duplicates/undismiss', { bookIds: [1] }],
    ]);
  });

  it('setKeeper() posts without a body', () => {
    service.setKeeper(9).subscribe();
    expect(post).toHaveBeenCalledWith('/books/9/keeper');
  });

  it('copies() unwraps the items envelope', () => {
    get.mockReturnValue(of({ items: [{ bookId: 2 }] }));
    let result: unknown;
    service.copies(1).subscribe((c) => (result = c));
    expect(get).toHaveBeenCalledWith('/books/1/copies');
    expect(result).toEqual([{ bookId: 2 }]);
  });

  it('builds the hidden-copy download URL with the keeper param (A46)', () => {
    expect(service.downloadPath(2, 5, 1)).toBe('/books/2/files/5/download?keeper=1');
    expect(service.downloadUrl(2, 5, 1)).toBe(`${API_BASE}/books/2/files/5/download?keeper=1`);
  });

  it('changes() folds a burst of frames for the library into one signal', () => {
    let count = 0;
    service.changes(() => 3, 100).subscribe(() => count++);
    topics.get(PushTopic.BooksRemove)!.next({ bookIds: [2], libraryId: 3 });
    topics.get(PushTopic.BookAdd)!.next({ books: [{ id: 2, libraryId: 3 }] });
    topics.get(PushTopic.LibraryHealth)!.next({ libraryId: 3 });
    vi.advanceTimersByTime(150);
    expect(count).toBe(1);
  });

  it('changes() ignores frames of other libraries and reacts to a reconnect', () => {
    let count = 0;
    service.changes(() => 3, 100).subscribe(() => count++);
    topics.get(PushTopic.BooksRemove)!.next({ bookIds: [2], libraryId: 4 });
    topics.get(PushTopic.LibraryHealth)!.next({ libraryId: 4 });
    vi.advanceTimersByTime(150);
    expect(count).toBe(0);
    reconnected$.next();
    vi.advanceTimersByTime(150);
    expect(count).toBe(1);
  });
});
