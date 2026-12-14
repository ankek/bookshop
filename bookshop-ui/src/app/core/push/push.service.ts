import { DestroyRef, Injectable, effect, inject, signal, untracked } from '@angular/core';
import { Observable, Subject, filter, map } from 'rxjs';

import { AuthService } from '../auth/auth.service';
import {
  ClientFrame,
  ControlTopic,
  PUSH_BACKOFF_MAX_MS,
  PUSH_BACKOFF_MIN_MS,
  PUSH_RANDOM,
  PUSH_SOCKET_FACTORY,
  PUSH_TIMERS,
  PushCloseCode,
  PushEnvelope,
  PushSocket,
  SUBSCRIBABLE_TOPICS,
} from './push.types';

/**
 * PushService is the single WebSocket to `/ws`.
 *
 * It connects while the user is signed in, authenticates with an `auth` frame,
 * and fans envelopes out per topic. Consumers call `on(topic)`; they never see
 * the socket, reconnects or re-subscription.
 */
@Injectable({ providedIn: 'root' })
export class PushService {
  private readonly auth = inject(AuthService);
  private readonly makeSocket = inject(PUSH_SOCKET_FACTORY);
  private readonly timers = inject(PUSH_TIMERS);
  private readonly random = inject(PUSH_RANDOM);

  private readonly connectedState = signal(false);
  /** True once the server acknowledged the auth frame on the current socket. */
  readonly connected = this.connectedState.asReadonly();

  private readonly messages = new Subject<PushEnvelope>();
  private readonly reconnectedSubject = new Subject<void>();
  /** Emits after every re-established connection (not the first), so screens can refetch what they missed. */
  readonly reconnected$: Observable<void> = this.reconnectedSubject.asObservable();

  private socket: PushSocket | null = null;
  private wanted = false;
  private attempt = 0;
  private retryTimer: unknown = null;
  private everConnected = false;
  private refreshedFor4401 = false;
  private sentToken: string | null = null;
  private readonly subscribers = new Map<string, number>();

  constructor() {
    // Follows the session: connect on sign-in, drop on sign-out, and re-send
    // the auth frame whenever the access token is replaced by a refresh.
    effect(() => {
      const token = this.auth.token();
      untracked(() => {
        if (token === null) {
          this.disconnect();
        } else if (!this.wanted) {
          this.connect();
        } else if (this.socket && this.sentToken !== null && token !== this.sentToken) {
          this.sendAuth(this.socket, token);
        }
      });
    });
    inject(DestroyRef).onDestroy(() => this.disconnect());
  }

  /** Starts (or keeps) the connection. Safe to call repeatedly. */
  connect(): void {
    this.wanted = true;
    if (this.socket || this.retryTimer !== null) return;
    this.open();
  }

  /** Closes the socket and stops reconnecting. */
  disconnect(): void {
    this.wanted = false;
    this.clearRetry();
    this.attempt = 0;
    this.refreshedFor4401 = false;
    this.everConnected = false;
    const socket = this.socket;
    this.socket = null;
    this.sentToken = null;
    this.connectedState.set(false);
    if (socket) {
      detach(socket);
      socket.close(1000);
    }
  }

  /**
   * Payloads for one topic. Subscribable topics (e.g. the admin log) send a
   * subscribe frame while at least one consumer is listening.
   */
  on<T>(topic: string): Observable<T> {
    return new Observable<T>((subscriber) => {
      const sub = this.messages
        .pipe(
          filter((m) => m.topic === topic),
          map((m) => m.payload as T),
        )
        .subscribe(subscriber);
      this.retain(topic);
      return () => {
        sub.unsubscribe();
        this.release(topic);
      };
    });
  }

  private retain(topic: string): void {
    const n = (this.subscribers.get(topic) ?? 0) + 1;
    this.subscribers.set(topic, n);
    if (n === 1 && SUBSCRIBABLE_TOPICS.includes(topic) && this.connectedState()) {
      this.send({ type: 'subscribe', topic });
    }
  }

  private release(topic: string): void {
    const n = (this.subscribers.get(topic) ?? 0) - 1;
    if (n > 0) {
      this.subscribers.set(topic, n);
      return;
    }
    this.subscribers.delete(topic);
    if (SUBSCRIBABLE_TOPICS.includes(topic) && this.connectedState()) {
      this.send({ type: 'unsubscribe', topic });
    }
  }

  private open(): void {
    const socket = this.makeSocket(pushUrl());
    this.socket = socket;
    socket.onopen = () => {
      const token = this.auth.token();
      if (token === null) {
        this.disconnect();
        return;
      }
      this.sendAuth(socket, token);
    };
    socket.onmessage = (event) => this.handleMessage(socket, event.data);
    socket.onclose = (event) => this.handleClose(socket, event.code);
    socket.onerror = () => {
      // A close event always follows; reconnect logic lives there.
    };
  }

  private sendAuth(socket: PushSocket, token: string): void {
    this.sentToken = token;
    socket.send(JSON.stringify({ type: 'auth', token } satisfies ClientFrame));
  }

  private send(frame: ClientFrame): void {
    this.socket?.send(JSON.stringify(frame));
  }

  private handleMessage(socket: PushSocket, data: unknown): void {
    if (socket !== this.socket || typeof data !== 'string') return;
    let envelope: PushEnvelope;
    try {
      envelope = JSON.parse(data) as PushEnvelope;
    } catch {
      return;
    }
    if (typeof envelope?.topic !== 'string') return;

    if (envelope.topic === ControlTopic.Authenticated) {
      const wasConnected = this.connectedState();
      this.connectedState.set(true);
      this.attempt = 0;
      this.refreshedFor4401 = false;
      if (!wasConnected) {
        // Subscriptions are per-socket server-side.
        for (const topic of this.subscribers.keys()) {
          if (SUBSCRIBABLE_TOPICS.includes(topic)) this.send({ type: 'subscribe', topic });
        }
        if (this.everConnected) this.reconnectedSubject.next();
        this.everConnected = true;
      }
      return;
    }
    this.messages.next(envelope);
  }

  private handleClose(socket: PushSocket, code: number): void {
    if (socket !== this.socket) return;
    this.socket = null;
    this.sentToken = null;
    this.connectedState.set(false);
    if (!this.wanted) return;

    if (code === PushCloseCode.Forbidden) {
      this.wanted = false;
      return;
    }
    if (code === PushCloseCode.Unauthorized) {
      if (this.refreshedFor4401) {
        // Refreshing did not help; the session is over. Stop quietly — the
        // HTTP interceptor owns sending the user to sign in.
        this.wanted = false;
        return;
      }
      this.refreshedFor4401 = true;
      this.auth.refresh().subscribe({
        next: () => {
          if (this.wanted) this.open();
        },
        error: () => {
          this.wanted = false;
        },
      });
      return;
    }
    this.scheduleReconnect();
  }

  private scheduleReconnect(): void {
    const base = Math.min(PUSH_BACKOFF_MAX_MS, PUSH_BACKOFF_MIN_MS * 2 ** this.attempt);
    // Equal jitter keeps the 1 s floor so a thundering herd still spreads out.
    const delay = Math.max(PUSH_BACKOFF_MIN_MS, Math.round(base * (0.5 + this.random() * 0.5)));
    this.attempt++;
    this.retryTimer = this.timers.setTimeout(() => {
      this.retryTimer = null;
      if (this.wanted) this.open();
    }, delay);
  }

  private clearRetry(): void {
    if (this.retryTimer !== null) {
      this.timers.clearTimeout(this.retryTimer);
      this.retryTimer = null;
    }
  }
}

function detach(socket: PushSocket): void {
  socket.onopen = socket.onmessage = socket.onclose = socket.onerror = null;
}

/** `/ws` on the page's own origin, ws or wss to match. */
export function pushUrl(): string {
  const { protocol, host } = window.location;
  return `${protocol === 'https:' ? 'wss:' : 'ws:'}//${host}/ws`;
}
