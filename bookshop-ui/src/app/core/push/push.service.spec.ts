import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { beforeEach, describe, expect, it } from 'vitest';

import { API_BASE } from '../api/api';
import { AuthService } from '../auth/auth.service';
import { PushService } from './push.service';
import { PUSH_RANDOM, PUSH_SOCKET_FACTORY, PUSH_TIMERS, PushSocket, PushTopic } from './push.types';

class FakeSocket implements PushSocket {
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: ((event: { code: number }) => void) | null = null;
  onerror: (() => void) | null = null;
  sent: Record<string, unknown>[] = [];
  closed = false;
  constructor(readonly url: string) {}
  send(data: string): void {
    this.sent.push(JSON.parse(data));
  }
  close(): void {
    this.closed = true;
  }
  open(): void {
    this.onopen?.();
  }
  receive(frame: unknown): void {
    this.onmessage?.({ data: JSON.stringify(frame) });
  }
  authed(): void {
    this.receive({ topic: '/control/authenticated', payload: { expiresIn: 900 } });
  }
  drop(code: number): void {
    this.onclose?.({ code });
  }
}

function tokens(access: string, refresh = 'r') {
  return { accessToken: access, refreshToken: refresh, tokenType: 'Bearer', expiresIn: 900 };
}

describe('PushService', () => {
  let sockets: FakeSocket[];
  let timers: { fn: () => void; ms: number; id: number; live: boolean }[];
  let backend: HttpTestingController;
  let auth: AuthService;
  let push: PushService;

  function lastSocket(): FakeSocket {
    return sockets[sockets.length - 1];
  }
  function fireTimer(): number {
    const t = timers.find((x) => x.live)!;
    t.live = false;
    t.fn();
    return t.ms;
  }
  function signIn(token = 'a1'): void {
    localStorage.setItem('bookshop.accessToken', token);
    localStorage.setItem('bookshop.refreshToken', 'r1');
  }
  function start(): void {
    auth = TestBed.inject(AuthService);
    push = TestBed.inject(PushService);
    TestBed.tick();
  }

  beforeEach(() => {
    localStorage.clear();
    sockets = [];
    timers = [];
    TestBed.configureTestingModule({
      providers: [
        provideHttpClient(),
        provideHttpClientTesting(),
        {
          provide: PUSH_SOCKET_FACTORY,
          useValue: (url: string) => (sockets.push(new FakeSocket(url)), lastSocket()),
        },
        {
          provide: PUSH_TIMERS,
          useValue: {
            setTimeout: (fn: () => void, ms: number) => {
              const t = { fn, ms, id: timers.length, live: true };
              timers.push(t);
              return t.id;
            },
            clearTimeout: (id: number) => {
              timers[id].live = false;
            },
          },
        },
        { provide: PUSH_RANDOM, useValue: () => 1 },
      ],
    });
    backend = TestBed.inject(HttpTestingController);
  });

  it('does not connect while signed out', () => {
    start();
    expect(sockets).toHaveLength(0);
  });

  it('connects to /ws, sends the auth frame, and flips connected on acknowledgement', () => {
    signIn('a1');
    start();
    expect(lastSocket().url).toBe(
      `${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/ws`,
    );
    lastSocket().open();
    expect(lastSocket().sent).toEqual([{ type: 'auth', token: 'a1' }]);
    expect(push.connected()).toBe(false);
    lastSocket().authed();
    expect(push.connected()).toBe(true);
  });

  it('delivers payloads by topic only', () => {
    signIn();
    start();
    const got: unknown[] = [];
    push.on(PushTopic.BookAdd).subscribe((p) => got.push(p));
    lastSocket().open();
    lastSocket().authed();
    lastSocket().receive({ topic: PushTopic.BookAdd, payload: { id: 1 } });
    lastSocket().receive({ topic: PushTopic.BookUpdate, payload: { id: 2 } });
    expect(got).toEqual([{ id: 1 }]);
  });

  it('subscribes subscribable topics once connected and unsubscribes with the last listener', () => {
    signIn();
    start();
    lastSocket().open();
    const sub = push.on(PushTopic.Log).subscribe();
    lastSocket().authed();
    expect(lastSocket().sent).toContainEqual({ type: 'subscribe', topic: PushTopic.Log });
    sub.unsubscribe();
    expect(lastSocket().sent).toContainEqual({ type: 'unsubscribe', topic: PushTopic.Log });
  });

  it('reconnects with jittered backoff between 1 and 30 seconds and emits reconnected$', () => {
    signIn();
    start();
    let reconnects = 0;
    push.reconnected$.subscribe(() => reconnects++);
    lastSocket().open();
    lastSocket().authed();
    expect(reconnects).toBe(0);

    const delays: number[] = [];
    for (let i = 0; i < 7; i++) {
      lastSocket().drop(1001);
      expect(push.connected()).toBe(false);
      delays.push(fireTimer());
      lastSocket().open();
    }
    expect(delays).toEqual([1000, 2000, 4000, 8000, 16000, 30000, 30000]);

    lastSocket().authed();
    expect(reconnects).toBe(1);
    // A successful connection resets the backoff.
    lastSocket().drop(4408);
    expect(fireTimer()).toBe(1000);
  });

  it('re-sends the auth frame when the access token is refreshed', () => {
    signIn('a1');
    start();
    lastSocket().open();
    lastSocket().authed();
    auth.refresh().subscribe();
    backend.expectOne(`${API_BASE}/auth/refresh`).flush(tokens('a2', 'r2'));
    TestBed.tick();
    expect(lastSocket().sent).toContainEqual({ type: 'auth', token: 'a2' });
  });

  it('refreshes once on 4401, then reconnects with the new token', () => {
    signIn('a1');
    start();
    lastSocket().open();
    lastSocket().drop(4401);
    backend.expectOne(`${API_BASE}/auth/refresh`).flush(tokens('a2', 'r2'));
    expect(sockets).toHaveLength(2);
    lastSocket().open();
    expect(lastSocket().sent).toEqual([{ type: 'auth', token: 'a2' }]);

    // Rejected again without an acknowledgement in between: no second refresh.
    lastSocket().drop(4401);
    backend.expectNone(`${API_BASE}/auth/refresh`);
    expect(sockets).toHaveLength(2);
    expect(timers.filter((t) => t.live)).toHaveLength(0);
  });

  it('allows another refresh after a successful authentication', () => {
    signIn('a1');
    start();
    lastSocket().open();
    lastSocket().drop(4401);
    backend.expectOne(`${API_BASE}/auth/refresh`).flush(tokens('a2', 'r2'));
    lastSocket().open();
    lastSocket().authed();
    lastSocket().drop(4401);
    backend.expectOne(`${API_BASE}/auth/refresh`).flush(tokens('a3', 'r3'));
    expect(sockets).toHaveLength(3);
  });

  it('gives up when the 4401 refresh fails', () => {
    signIn();
    start();
    lastSocket().open();
    lastSocket().drop(4401);
    backend
      .expectOne(`${API_BASE}/auth/refresh`)
      .flush(
        { error: { code: 'REFRESH_TOKEN_INVALID', message: 'x' } },
        { status: 401, statusText: 'Unauthorized' },
      );
    expect(sockets).toHaveLength(1);
    expect(timers.filter((t) => t.live)).toHaveLength(0);
  });

  it('does not reconnect after 4403', () => {
    signIn();
    start();
    lastSocket().open();
    lastSocket().drop(4403);
    expect(timers).toHaveLength(0);
    expect(sockets).toHaveLength(1);
  });

  it('disconnects on sign-out and cancels a pending retry', () => {
    signIn();
    start();
    const first = lastSocket();
    first.open();
    first.authed();
    first.drop(1001);
    auth.clear();
    TestBed.tick();
    expect(timers.filter((t) => t.live)).toHaveLength(0);
    expect(push.connected()).toBe(false);
    expect(sockets).toHaveLength(1);
  });
});
