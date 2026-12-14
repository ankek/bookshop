import { HttpClient, HttpResponse } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';
import { map } from 'rxjs/operators';

import { API_BASE } from '../api/api';

/**
 * DownloadService saves a book file to disk.
 *
 * The download route is on the bearer chain, and a plain link cannot send the
 * header, so the file is fetched as a blob and handed to a synthetic anchor.
 * The whole file passes through memory: acceptable for books, and the reason
 * the deferred zip-all download is not built this way.
 */
@Injectable({ providedIn: 'root' })
export class DownloadService {
  private readonly http = inject(HttpClient);

  book(bookId: number, fallbackName: string): Observable<void> {
    return this.fetch(`${API_BASE}/books/${bookId}/download`, fallbackName);
  }

  /** `keeperId` is required for a hidden copy's file and ignored by the server otherwise (A46). */
  file(bookId: number, fileId: number, fallbackName: string, keeperId?: number): Observable<void> {
    const keeper = keeperId == null ? '' : `?keeper=${keeperId}`;
    return this.fetch(
      `${API_BASE}/books/${bookId}/files/${fileId}/download${keeper}`,
      fallbackName,
    );
  }

  private fetch(url: string, fallbackName: string): Observable<void> {
    return this.http
      .get(url, { observe: 'response', responseType: 'blob' })
      .pipe(map((response) => save(response, fallbackName)));
  }
}

function save(response: HttpResponse<Blob>, fallbackName: string): void {
  const blob = response.body;
  if (!blob) return;

  const name = filename(response.headers.get('Content-Disposition')) ?? fallbackName;
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = name;
  anchor.rel = 'noopener';
  document.body.appendChild(anchor);
  anchor.click();
  anchor.remove();
  // Revoking immediately can cancel the save in some browsers; a tick is
  // enough for the download to have taken its own reference.
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

/**
 * Reads the filename from a Content-Disposition header, preferring the
 * RFC 5987 `filename*` form the server sends for non-ASCII titles.
 */
export function filename(header: string | null): string | null {
  if (!header) return null;

  const extended = /filename\*=UTF-8''([^;]+)/i.exec(header);
  if (extended) {
    try {
      return decodeURIComponent(extended[1].trim());
    } catch {
      /* fall through to the plain form */
    }
  }

  const plain = /filename="?([^";]+)"?/i.exec(header);
  return plain ? plain[1].trim() : null;
}
