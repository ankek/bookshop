import { HttpClient, HttpErrorResponse, HttpParams } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Observable, throwError } from 'rxjs';
import { catchError } from 'rxjs/operators';

import { ApiErrorBody, ApiErrorCode } from './types';

/**
 * ApiError is a server error body, unwrapped.
 *
 * Every service rejects with one of these rather than an HttpErrorResponse, so
 * screens branch on `code` — a stable contract value — instead of on a status
 * number several different failures share.
 */
export class ApiError extends Error {
  constructor(
    readonly code: ApiErrorCode,
    override readonly message: string,
    readonly status: number,
    readonly details: unknown = null,
  ) {
    super(message);
    this.name = 'ApiError';
  }

  /** True when re-authenticating could plausibly fix this. */
  get isAuthFailure(): boolean {
    return (
      this.code === 'UNAUTHORIZED' ||
      this.code === 'TOKEN_EXPIRED' ||
      this.code === 'REFRESH_TOKEN_INVALID'
    );
  }
}

/** The one place the API's base path is written down. */
export const API_BASE = '/api/v1';

@Injectable({ providedIn: 'root' })
export class Api {
  private readonly http = inject(HttpClient);

  get<T>(path: string, params?: Record<string, unknown>): Observable<T> {
    return this.http.get<T>(API_BASE + path, { params: toParams(params) }).pipe(catchError(unwrap));
  }

  post<T>(path: string, body?: unknown): Observable<T> {
    return this.http.post<T>(API_BASE + path, body ?? null).pipe(catchError(unwrap));
  }

  put<T>(path: string, body?: unknown): Observable<T> {
    return this.http.put<T>(API_BASE + path, body ?? null).pipe(catchError(unwrap));
  }

  delete<T>(path: string, params?: Record<string, unknown>): Observable<T> {
    return this.http
      .delete<T>(API_BASE + path, { params: toParams(params) })
      .pipe(catchError(unwrap));
  }
}

/**
 * toParams renders a query object, repeating a key per value for the
 * multi-valued filters.
 *
 * The server ORs within a kind and ANDs across kinds (§7.4), so `author=A&
 * author=B` widens and `author=A&language=en` narrows. Undefined, null, and
 * empty-string values are dropped rather than sent as empty parameters, which
 * the server would treat as a filter matching nothing.
 */
export function toParams(query?: Record<string, unknown>): HttpParams {
  let params = new HttpParams();
  if (!query) return params;

  for (const [key, value] of Object.entries(query)) {
    if (value === undefined || value === null || value === '') continue;

    if (Array.isArray(value)) {
      for (const item of value) {
        if (item === undefined || item === null || item === '') continue;
        params = params.append(key, String(item));
      }
    } else {
      params = params.set(key, String(value));
    }
  }
  return params;
}

/** Turns an HttpErrorResponse into an ApiError, tolerating a non-JSON body. */
function unwrap(error: unknown): Observable<never> {
  if (error instanceof ApiError) return throwError(() => error);

  if (error instanceof HttpErrorResponse) {
    const body = error.error as Partial<ApiErrorBody> | null;

    if (body && typeof body === 'object' && typeof body.code === 'string') {
      return throwError(
        () =>
          new ApiError(
            body.code as ApiErrorCode,
            body.message ?? 'Request failed',
            body.status ?? error.status,
            body.details ?? null,
          ),
      );
    }

    // A gateway, a proxy, or a dropped connection: no API error body to read.
    // status 0 is the browser refusing to tell us why, which is almost always
    // the server being unreachable.
    return throwError(
      () =>
        new ApiError(
          'INTERNAL_ERROR',
          error.status === 0 ? 'Cannot reach the server' : error.message,
          error.status,
        ),
    );
  }

  return throwError(() => new ApiError('INTERNAL_ERROR', 'Unexpected error', 0));
}
