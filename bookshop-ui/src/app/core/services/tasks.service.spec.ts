import { signal } from '@angular/core';
import { TestBed } from '@angular/core/testing';
import { Observable, Subject, of } from 'rxjs';
import { Mock, afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { Api } from '../api/api';
import { Page, Task } from '../api/types';
import { PushService } from '../push/push.service';
import { PushTopic } from '../push/push.types';
import { TasksService } from './tasks.service';

function task(id: string, status: Task['status'] = 'RUNNING', processed = 0): Task {
  return {
    id,
    type: 'LIBRARY_SCAN',
    status,
    libraryId: 1,
    progress: { processed, total: 10, currentFile: '' },
    startedAt: '2026-01-01T00:00:00Z',
    finishedAt: null,
    error: null,
  };
}

function page(...content: Task[]): Page<Task> {
  return {
    content,
    totalElements: content.length,
    totalPages: 1,
    number: 0,
    size: 20,
    first: true,
    last: true,
    numberOfElements: content.length,
    empty: content.length === 0,
    sort: { sorted: true, unsorted: false, empty: false },
  };
}

describe('TasksService push gating', () => {
  const connected = signal(false);
  const reconnected$ = new Subject<void>();
  const topics = new Map<string, Subject<unknown>>();
  let list: Mock<() => Observable<Page<Task>>>;
  let get: Mock<(id: string) => Observable<Task>>;
  let service: TasksService;

  function emit(topic: string, payload: unknown): void {
    topics.get(topic)?.next(payload);
  }

  beforeEach(() => {
    vi.useFakeTimers();
    connected.set(false);
    topics.clear();
    list = vi.fn<() => Observable<Page<Task>>>(() => of(page(task('a'))));
    get = vi.fn<(id: string) => Observable<Task>>((id) => of(task(id)));
    TestBed.configureTestingModule({
      providers: [
        {
          provide: Api,
          useValue: { get: (url: string) => (url === '/tasks' ? list() : get(url.slice(7))) },
        },
        {
          provide: PushService,
          useValue: {
            connected,
            reconnected$,
            on: (topic: string): Observable<unknown> => {
              if (!topics.has(topic)) topics.set(topic, new Subject());
              return topics.get(topic)!;
            },
          },
        },
      ],
    });
    service = TestBed.inject(TasksService);
  });

  afterEach(() => vi.useRealTimers());

  it('polls the list at the interval while push is disconnected', () => {
    const sub = service.watchList(5, 1000).subscribe();
    expect(list).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(3000);
    expect(list).toHaveBeenCalledTimes(4);
    sub.unsubscribe();
  });

  it('stops polling while connected and patches the list from push events', () => {
    connected.set(true);
    const seen: (Page<Task> | null)[] = [];
    const sub = service.watchList(5, 1000).subscribe((p) => seen.push(p));
    vi.advanceTimersByTime(5000);
    expect(list).toHaveBeenCalledTimes(1);

    emit(PushTopic.TaskProgress, task('a', 'RUNNING', 7));
    emit(PushTopic.LibraryScanProgress, task('b', 'RUNNING', 1));
    const last = seen[seen.length - 1]!;
    expect(last.content.map((t) => [t.id, t.progress.processed])).toEqual([
      ['b', 1],
      ['a', 7],
    ]);
    sub.unsubscribe();
  });

  it('resumes polling when push drops', () => {
    connected.set(true);
    const sub = service.watchList(5, 1000).subscribe();
    vi.advanceTimersByTime(2000);
    expect(list).toHaveBeenCalledTimes(1);
    connected.set(false);
    vi.advanceTimersByTime(2000);
    expect(list).toHaveBeenCalledTimes(3);
    sub.unsubscribe();
  });

  it('refetches the list on reconnected$', () => {
    connected.set(true);
    const sub = service.watchList(5, 1000).subscribe();
    reconnected$.next();
    expect(list).toHaveBeenCalledTimes(2);
    sub.unsubscribe();
  });

  it('poll(id) uses push while connected and completes on a terminal event', () => {
    connected.set(true);
    const seen: Task[] = [];
    let done = false;
    service.poll('a').subscribe({ next: (t) => seen.push(t), complete: () => (done = true) });
    vi.advanceTimersByTime(5000);
    expect(get).not.toHaveBeenCalled();

    emit(PushTopic.TaskProgress, task('other', 'COMPLETED'));
    emit(PushTopic.TaskProgress, task('a', 'RUNNING', 3));
    expect(done).toBe(false);
    emit(PushTopic.LibraryScanProgress, task('a', 'COMPLETED', 10));
    expect(seen.map((t) => t.status)).toEqual(['RUNNING', 'COMPLETED']);
    expect(done).toBe(true);
  });

  it('poll(id) polls while disconnected and refetches on reconnect', () => {
    const sub = service.poll('a').subscribe();
    vi.advanceTimersByTime(0);
    expect(get).toHaveBeenCalledTimes(1);
    vi.advanceTimersByTime(1000);
    expect(get).toHaveBeenCalledTimes(2);
    connected.set(true);
    vi.advanceTimersByTime(3000);
    expect(get).toHaveBeenCalledTimes(2);
    reconnected$.next();
    expect(get).toHaveBeenCalledTimes(3);
    sub.unsubscribe();
  });
});
