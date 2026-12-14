import { Injectable, inject } from '@angular/core';
import { Observable, merge, of, timer } from 'rxjs';
import { catchError, filter, map, scan, startWith, switchMap, takeWhile } from 'rxjs/operators';

import { Api, ApiError } from '../api/api';
import { Page, Task, isTerminal } from '../api/types';
import { PushService } from '../push/push.service';
import { PushTopic } from '../push/push.types';

/** How often a running task is polled while push is not connected (A24 fallback). */
const POLL_MS = 1000;

/**
 * Payload of `/queue/task-progress` (and its `/queue/library-scan-progress`
 * alias): the same task DTO the REST API returns, so it merges into any
 * fetched list by id. See bookshop-api/internal/push/envelope.go.
 */
export type TaskProgressPayload = Task;

@Injectable({ providedIn: 'root' })
export class TasksService {
  private readonly api = inject(Api);
  private readonly push = inject(PushService);

  list(page = 0, size = 20): Observable<Page<Task>> {
    return this.api.get<Page<Task>>('/tasks', { page, size, sort: 'startedAt,desc' });
  }

  get(id: string): Observable<Task> {
    return this.api.get<Task>(`/tasks/${id}`);
  }

  cancel(id: string): Observable<void> {
    return this.api.delete<void>(`/tasks/${id}`);
  }

  /** Task snapshots pushed by the server (scan progress arrives on an alias topic too). */
  events(): Observable<TaskProgressPayload> {
    return merge(
      this.push.on<TaskProgressPayload>(PushTopic.TaskProgress),
      this.push.on<TaskProgressPayload>(PushTopic.LibraryScanProgress),
    );
  }

  /**
   * Emits a task until it reaches a terminal state, then completes.
   *
   * The terminal value is emitted before completing so a subscriber sees the
   * final counts and any error, not just the last running snapshot. Polls only
   * while push is disconnected; one fetch runs at subscribe and after every
   * reconnect so nothing missed in the gap is lost.
   */
  poll(id: string): Observable<Task> {
    return merge(
      timer(0, POLL_MS).pipe(
        filter(() => !this.push.connected()),
        switchMap(() => this.get(id)),
      ),
      this.push.reconnected$.pipe(switchMap(() => this.get(id))),
      this.events().pipe(filter((task) => task.id === id)),
    ).pipe(takeWhile((task) => !isTerminal(task.status), true));
  }

  /**
   * Keeps a page of recent tasks fresh: fetched at subscribe and on reconnect,
   * polled every `intervalMs` only while push is disconnected, and patched in
   * place from push events otherwise. Emits null if a fetch fails.
   */
  watchList(
    size: number,
    intervalMs: number,
    onError?: (error: ApiError) => void,
  ): Observable<Page<Task> | null> {
    const fetch = () =>
      this.list(0, size).pipe(
        map((page): ListItem => ({ page })),
        catchError((error: ApiError) => {
          onError?.(error);
          return of<ListItem>({ page: null });
        }),
      );
    const polled = timer(intervalMs, intervalMs).pipe(
      filter(() => !this.push.connected()),
      switchMap(fetch),
    );
    const refetched = this.push.reconnected$.pipe(switchMap(fetch));
    const initial = fetch();

    return merge(
      merge(initial, polled, refetched),
      this.events().pipe(map((task): ListItem => ({ task }))),
    ).pipe(
      scan<ListItem, Page<Task> | null>(
        (state, item) => ('task' in item ? applyTask(state, item.task) : item.page),
        null,
      ),
      startWith<Page<Task> | null, [null]>(null),
    );
  }
}

type ListItem = { page: Page<Task> | null } | { task: Task };

function applyTask(page: Page<Task> | null, task: Task): Page<Task> | null {
  if (!page) return page;
  const known = page.content.some((t) => t.id === task.id);
  const content = known
    ? page.content.map((t) => (t.id === task.id ? task : t))
    : [task, ...page.content].slice(0, page.size || page.content.length + 1);
  return { ...page, content, empty: content.length === 0 };
}
