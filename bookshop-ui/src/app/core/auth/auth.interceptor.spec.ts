import { HttpClient, provideHttpClient, withInterceptors } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { beforeEach, describe, expect, it } from 'vitest';

import { API_BASE } from '../api/api';
import { AuthService } from './auth.service';
import { authInterceptor } from './auth.interceptor';

/** A 401 in the API's error shape (§5). */
function expired() {
  return {
    status: 401,
    statusText: 'Unauthorized',
    body: { code: 'TOKEN_EXPIRED', message: 'Invalid or expired token', status: 401 },
  };
}

describe('authInterceptor', () => {
  let http: HttpClient;
  let backend: HttpTestingController;
  let auth: AuthService;

  beforeEach(() => {
    localStorage.clear();
    TestBed.configureTestingModule({
      providers: [
        provideHttpClient(withInterceptors([authInterceptor])),
        provideHttpClientTesting(),
      ],
    });

    http = TestBed.inject(HttpClient);
    backend = TestBed.inject(HttpTestingController);
    auth = TestBed.inject(AuthService);
  });

  function signIn(): void {
    http.post(`${API_BASE}/auth/login`, {}).subscribe();
    const login = backend.expectOne(`${API_BASE}/auth/login`);
    login.flush({
      accessToken: 'access-1',
      refreshToken: 'refresh-1',
      tokenType: 'Bearer',
      expiresIn: 900,
    });
    // The service, not the interceptor, owns the tokens; store them the way a
    // real login would.
    auth['store']({
      accessToken: 'access-1',
      refreshToken: 'refresh-1',
      tokenType: 'Bearer',
      expiresIn: 900,
    });
  }

  it('leaves the login request unauthenticated', () => {
    http.post(`${API_BASE}/auth/login`, {}).subscribe();
    const request = backend.expectOne(`${API_BASE}/auth/login`);

    expect(request.request.headers.has('Authorization')).toBe(false);
    request.flush({});
  });

  it('attaches the bearer token to API requests', () => {
    signIn();

    http.get(`${API_BASE}/books`).subscribe();
    const request = backend.expectOne(`${API_BASE}/books`);

    expect(request.request.headers.get('Authorization')).toBe('Bearer access-1');
    request.flush({});
  });

  it('refreshes once on an expired token and replays the original request', () => {
    signIn();

    let body: unknown;
    http.get(`${API_BASE}/books`).subscribe((value) => (body = value));

    backend.expectOne(`${API_BASE}/books`).flush(expired().body, expired());

    // The rotated pair replaces the stored one (§12.3).
    const refresh = backend.expectOne(`${API_BASE}/auth/refresh`);
    expect(refresh.request.body).toEqual({ refreshToken: 'refresh-1' });
    refresh.flush({
      accessToken: 'access-2',
      refreshToken: 'refresh-2',
      tokenType: 'Bearer',
      expiresIn: 900,
    });

    const replay = backend.expectOne(`${API_BASE}/books`);
    expect(replay.request.headers.get('Authorization')).toBe('Bearer access-2');
    replay.flush({ content: [] });

    expect(body).toEqual({ content: [] });
    expect(auth.token()).toBe('access-2');
  });

  it('refreshes once for several concurrent failures, not once each', () => {
    signIn();

    http.get(`${API_BASE}/books`).subscribe();
    http.get(`${API_BASE}/libraries`).subscribe();

    backend.expectOne(`${API_BASE}/books`).flush(expired().body, expired());
    backend.expectOne(`${API_BASE}/libraries`).flush(expired().body, expired());

    // One refresh: the second failure parks on the first rather than racing to
    // rotate a one-use refresh token.
    const refreshes = backend.match(`${API_BASE}/auth/refresh`);
    expect(refreshes.length).toBe(1);
    refreshes[0].flush({
      accessToken: 'access-2',
      refreshToken: 'refresh-2',
      tokenType: 'Bearer',
      expiresIn: 900,
    });

    backend.expectOne(`${API_BASE}/books`).flush({});
    backend.expectOne(`${API_BASE}/libraries`).flush({});
  });

  it('ends the session when the refresh itself fails', () => {
    signIn();

    let failed = false;
    http.get(`${API_BASE}/books`).subscribe({ error: () => (failed = true) });

    backend.expectOne(`${API_BASE}/books`).flush(expired().body, expired());
    backend
      .expectOne(`${API_BASE}/auth/refresh`)
      .flush(
        { code: 'REFRESH_TOKEN_INVALID', message: 'no', status: 401 },
        { status: 401, statusText: 'Unauthorized' },
      );

    expect(failed).toBe(true);
    expect(auth.token()).toBeNull();
  });
});
