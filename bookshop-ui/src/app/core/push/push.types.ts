import { InjectionToken } from '@angular/core';

/** Emitted destinations; mirrors bookshop-api/internal/push/registry.go. */
export const PushTopic = {
  TaskProgress: '/queue/task-progress',
  BookAdd: '/queue/book-add',
  BookUpdate: '/queue/book-update',
  BooksRemove: '/queue/books-remove',
  BookCoverUpdate: '/queue/book-cover-update',
  LibraryHealth: '/queue/library-health',
  Log: '/queue/log',
  SessionRevoked: '/queue/session-revoked',
  LibraryScanProgress: '/queue/library-scan-progress',
} as const;

/** Reserved by the server: registered, never emitted. */
export const ReservedPushTopic = {
  BookMetadataUpdate: '/queue/book-metadata-update',
  BookMetadataBatchUpdate: '/queue/book-metadata-batch-update',
  BookMetadataBatchProgress: '/queue/book-metadata-batch-progress',
  BookImportFile: '/queue/bookimport-file',
} as const;

export const ControlTopic = {
  Authenticated: '/control/authenticated',
  Error: '/control/error',
} as const;

export type PushTopicName = (typeof PushTopic)[keyof typeof PushTopic];

/** Topics delivered only after an explicit subscribe frame (admin log stream). */
export const SUBSCRIBABLE_TOPICS: readonly string[] = [PushTopic.Log];

/** Client -> server frames. */
export type ClientFrame =
  | { type: 'auth'; token: string }
  | { type: 'subscribe'; topic: string }
  | { type: 'unsubscribe'; topic: string };

/** Server -> client envelope. */
export interface PushEnvelope<T = unknown> {
  topic: string;
  payload: T;
}

export const PushCloseCode = {
  Shutdown: 1001,
  Unauthorized: 4401,
  Forbidden: 4403,
  SlowConsumer: 4408,
} as const;

/** The subset of WebSocket the service uses, so tests can fake it. */
export interface PushSocket {
  onopen: (() => void) | null;
  onmessage: ((event: { data: unknown }) => void) | null;
  onclose: ((event: { code: number }) => void) | null;
  onerror: (() => void) | null;
  send(data: string): void;
  close(code?: number): void;
}

export type PushSocketFactory = (url: string) => PushSocket;

export interface PushTimers {
  setTimeout(fn: () => void, ms: number): unknown;
  clearTimeout(handle: unknown): void;
}

export const PUSH_SOCKET_FACTORY = new InjectionToken<PushSocketFactory>('PUSH_SOCKET_FACTORY', {
  providedIn: 'root',
  factory: () => (url) => new WebSocket(url) as unknown as PushSocket,
});

export const PUSH_TIMERS = new InjectionToken<PushTimers>('PUSH_TIMERS', {
  providedIn: 'root',
  factory: () => ({
    setTimeout: (fn, ms) => setTimeout(fn, ms),
    clearTimeout: (h) => clearTimeout(h as ReturnType<typeof setTimeout>),
  }),
});

export const PUSH_RANDOM = new InjectionToken<() => number>('PUSH_RANDOM', {
  providedIn: 'root',
  factory: () => Math.random,
});

export const PUSH_BACKOFF_MIN_MS = 1000;
export const PUSH_BACKOFF_MAX_MS = 30000;
