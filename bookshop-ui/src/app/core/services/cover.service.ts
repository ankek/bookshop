import { HttpClient } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Observable, Subject, of } from 'rxjs';
import { catchError, map, shareReplay } from 'rxjs/operators';

import { API_BASE } from '../api/api';

/** Object URLs held at once. Beyond this the oldest is revoked (§ browser). */
const CACHE_LIMIT = 240;

/**
 * CoverService fetches cover images as blobs.
 *
 * An `<img src>` cannot send an Authorization header, which is why the API
 * offers a scoped cover token (§12.6). Fetching the blob through HttpClient
 * takes the ordinary bearer chain instead: one request per cover rather than a
 * token request plus an image request, and no token in a URL that could end up
 * in a log or a referrer. The media chain sends `Cache-Control: no-store`, so
 * this map is the only cover cache there is; it is bounded and revokes what it
 * evicts, because an unrevoked object URL is a leak that lives until reload.
 */
@Injectable({ providedIn: 'root' })
export class CoverService {
  private readonly http = inject(HttpClient);
  private readonly cache = new Map<number, Observable<string | null>>();
  private readonly urls = new Map<number, string>();

  private readonly invalidatedSubject = new Subject<number>();
  /** Emits a book id whose cached cover was dropped, so mounted covers refetch. */
  readonly invalidated$ = this.invalidatedSubject.asObservable();

  /** Drops one cached cover (the server replaced it) and tells mounted covers. */
  invalidate(bookId: number): void {
    const url = this.urls.get(bookId);
    this.cache.delete(bookId);
    this.urls.delete(bookId);
    this.invalidatedSubject.next(bookId);
    // Revoke after subscribers have switched away from the old object URL.
    if (url) setTimeout(() => URL.revokeObjectURL(url), 5000);
  }

  cover(bookId: number): Observable<string | null> {
    const hit = this.cache.get(bookId);
    if (hit) return hit;

    const request = this.http
      .get(`${API_BASE}/media/book/${bookId}/cover`, { responseType: 'blob' })
      .pipe(
        map((blob) => {
          const url = URL.createObjectURL(blob);
          this.urls.set(bookId, url);
          this.evictIfFull();
          return url;
        }),
        // A book with no extractable cover is the normal case for a PDF whose
        // first page failed to render, not an error worth surfacing.
        catchError(() => of(null)),
        shareReplay({ bufferSize: 1, refCount: false }),
      );

    this.cache.set(bookId, request);
    return request;
  }

  /** Drops everything — used when a scan may have replaced cover images. */
  clear(): void {
    for (const url of this.urls.values()) URL.revokeObjectURL(url);
    this.urls.clear();
    this.cache.clear();
  }

  private evictIfFull(): void {
    while (this.urls.size > CACHE_LIMIT) {
      const [oldest, url] = this.urls.entries().next().value as [number, string];
      URL.revokeObjectURL(url);
      this.urls.delete(oldest);
      this.cache.delete(oldest);
    }
  }
}
