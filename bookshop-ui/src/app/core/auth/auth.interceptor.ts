import { HttpErrorResponse, HttpInterceptorFn, HttpRequest } from '@angular/common/http';
import { inject } from '@angular/core';
import { BehaviorSubject, Observable, throwError } from 'rxjs';
import { catchError, filter, switchMap, take } from 'rxjs/operators';

import { API_BASE } from '../api/api';
import { AuthService } from './auth.service';

/** Endpoints that must not carry a bearer token or trigger a refresh. */
const ANONYMOUS = [
  `${API_BASE}/auth/login`,
  `${API_BASE}/auth/refresh`,
  `${API_BASE}/setup`,
  `${API_BASE}/setup/status`,
  `${API_BASE}/settings/public`,
  `${API_BASE}/healthcheck`,
];

// One refresh at a time. Concurrent 401s park on this subject and replay once
// the new token lands, rather than each firing its own refresh and racing to
// rotate the same one-use refresh token (§12.3).
let refreshing = false;
const refreshed = new BehaviorSubject<string | null>(null);

export const authInterceptor: HttpInterceptorFn = (req, next) => {
  const auth = inject(AuthService);

  if (!req.url.startsWith(API_BASE) || ANONYMOUS.includes(req.url)) {
    return next(req);
  }

  const token = auth.token();
  const authed = token ? withToken(req, token) : req;

  return next(authed).pipe(
    catchError((error: unknown) => {
      if (!isExpired(error) || !auth.token()) return throwError(() => error);

      if (refreshing) {
        return refreshed.pipe(
          filter((value): value is string => value !== null),
          take(1),
          switchMap((fresh) => next(withToken(req, fresh))),
        );
      }

      refreshing = true;
      refreshed.next(null);

      return auth.refresh().pipe(
        switchMap((tokens) => {
          refreshing = false;
          refreshed.next(tokens.accessToken);
          return next(withToken(req, tokens.accessToken));
        }),
        catchError((refreshError: unknown) => {
          // The session is over: drop it so the guard sends the user to login
          // rather than looping on a token that will never verify again.
          refreshing = false;
          auth.clear();
          return throwError(() => refreshError);
        }),
      );
    }),
  );
};

function withToken<T>(req: HttpRequest<T>, token: string): HttpRequest<T> {
  return req.clone({ setHeaders: { Authorization: `Bearer ${token}` } });
}

/** True for the one failure a refresh can actually fix. */
function isExpired(error: unknown): error is HttpErrorResponse {
  if (!(error instanceof HttpErrorResponse) || error.status !== 401) return false;
  const code = (error.error as { code?: string } | null)?.code;
  return code === 'TOKEN_EXPIRED' || code === 'UNAUTHORIZED';
}

/** Test seam: the module-level refresh latch outlives a single request. */
export function resetRefreshState(): Observable<string | null> {
  refreshing = false;
  refreshed.next(null);
  return refreshed;
}
