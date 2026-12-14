import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { provideRouter } from '@angular/router';
import { TestBed } from '@angular/core/testing';
import { Subject } from 'rxjs';
import { beforeEach, describe, expect, it } from 'vitest';

import { API_BASE } from '../api/api';
import { AuthService } from './auth.service';
import { PushService } from '../push/push.service';
import { PushTopic } from '../push/push.types';
import { Permission, User } from '../api/types';

function user(overrides: Partial<User> = {}): User {
  return {
    id: 1,
    username: 'ada',
    email: null,
    admin: false,
    permissions: { CAN_DOWNLOAD: true } as Record<Permission, boolean>,
    libraryIds: [2],
    createdAt: '2026-09-02T10:15:30Z',
    updatedAt: '2026-09-02T10:15:30Z',
    ...overrides,
  };
}

describe('AuthService', () => {
  let auth: AuthService;
  let backend: HttpTestingController;

  beforeEach(() => {
    localStorage.clear();
    TestBed.configureTestingModule({
      providers: [
        provideHttpClient(),
        provideHttpClientTesting(),
        provideRouter([{ path: 'login', children: [] }]),
      ],
    });
    auth = TestBed.inject(AuthService);
    backend = TestBed.inject(HttpTestingController);
  });

  it('grants an administrator every capability without listing them', () => {
    auth.login('ada', 'x').subscribe();
    backend.expectOne(`${API_BASE}/auth/login`).flush({
      accessToken: 'a',
      refreshToken: 'r',
      tokenType: 'Bearer',
      expiresIn: 900,
    });
    backend
      .expectOne(`${API_BASE}/auth/me`)
      .flush(user({ admin: true, permissions: {} as Record<Permission, boolean> }));

    expect(auth.can('CAN_MANAGE_LIBRARY')).toBe(true);
    expect(auth.canSeeLibrary(99)).toBe(true);
  });

  it('grants a reader only what was assigned', () => {
    auth.login('ada', 'x').subscribe();
    backend.expectOne(`${API_BASE}/auth/login`).flush({
      accessToken: 'a',
      refreshToken: 'r',
      tokenType: 'Bearer',
      expiresIn: 900,
    });
    backend.expectOne(`${API_BASE}/auth/me`).flush(user());

    expect(auth.can('CAN_DOWNLOAD')).toBe(true);
    expect(auth.can('CAN_DELETE_BOOK')).toBe(false);
    expect(auth.canSeeLibrary(2)).toBe(true);
    expect(auth.canSeeLibrary(3)).toBe(false);
  });

  it('treats a stored token that no longer verifies as a session that ended', () => {
    localStorage.setItem('bookshop.accessToken', 'stale');
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({
      providers: [
        provideHttpClient(),
        provideHttpClientTesting(),
        provideRouter([{ path: 'login', children: [] }]),
      ],
    });
    const service = TestBed.inject(AuthService);
    const http = TestBed.inject(HttpTestingController);

    let result: User | null | undefined;
    service.restore().subscribe((value) => (result = value));
    http
      .expectOne(`${API_BASE}/auth/me`)
      .flush(
        { code: 'UNAUTHORIZED', message: 'no', status: 401 },
        { status: 401, statusText: 'Unauthorized' },
      );

    expect(result).toBeNull();
    expect(service.token()).toBeNull();
  });

  it('signs out locally even when the server cannot be reached', () => {
    auth['store']({ accessToken: 'a', refreshToken: 'r', tokenType: 'Bearer', expiresIn: 900 });

    let completed = false;
    auth.logout().subscribe(() => (completed = true));
    backend.expectOne(`${API_BASE}/auth/logout`).error(new ProgressEvent('offline'));

    expect(completed).toBe(true);
    expect(auth.token()).toBeNull();
  });

  it('signs out with the server reason when the session is revoked', () => {
    auth.login('ada', 'x').subscribe();
    backend.expectOne(`${API_BASE}/auth/login`).flush({
      accessToken: 'a',
      refreshToken: 'r',
      tokenType: 'Bearer',
      expiresIn: 900,
    });
    backend.expectOne(`${API_BASE}/auth/me`).flush(user());

    auth.signOut('revoked', 'revoked by administrator');

    expect(auth.isAuthenticated()).toBe(false);
    expect(auth.user()).toBeNull();
    expect(auth.signOutReason()).toBe('revoked by administrator');
    expect(localStorage.getItem('bookshop.accessToken')).toBeNull();
  });

  it('falls back to the cause when no reason is given', () => {
    auth.signOut('revoked');
    expect(auth.signOutReason()).toBe('revoked');
  });
});

describe('AuthService session-revoked push', () => {
  it('signs out with the pushed reason', () => {
    localStorage.setItem('bookshop.accessToken', 'a');
    const events = new Subject<{ reason?: string }>();
    const topics: string[] = [];
    TestBed.configureTestingModule({
      providers: [
        provideHttpClient(),
        provideHttpClientTesting(),
        provideRouter([{ path: 'login', children: [] }]),
        {
          provide: PushService,
          useValue: {
            on: (topic: string) => {
              topics.push(topic);
              return events.asObservable();
            },
          },
        },
      ],
    });
    const auth = TestBed.inject(AuthService);
    TestBed.tick();
    expect(auth.isAuthenticated()).toBe(true);
    expect(topics).toEqual([PushTopic.SessionRevoked]);

    events.next({ reason: 'x' });

    expect(auth.isAuthenticated()).toBe(false);
    expect(auth.signOutReason()).toBe('x');
  });
});
