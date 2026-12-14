import { Injectable, inject } from '@angular/core';
import { Observable, throwError } from 'rxjs';
import { catchError } from 'rxjs/operators';

import { Api, ApiError } from '../api/api';
import {
  BulkEditRequest,
  BulkEditResult,
  CandidatesRequest,
  CandidatesResponse,
  CoverUpdated,
  METADATA_GROUPS,
  METADATA_VALUE_GROUP,
  MetadataGroup,
  MetadataUpdateRequest,
  ProviderCoverRequest,
} from '../api/metadata.types';
import { Book } from '../api/types';

/**
 * A failed metadata request, with `VALIDATION_FAILED` details split per field.
 *
 * It is still an ApiError, so `app-error-banner` and every `instanceof ApiError`
 * branch keep working; the edit form additionally reads `fieldErrors` to put a
 * message under the input it belongs to.
 */
export class MetadataError extends ApiError {
  constructor(
    source: ApiError,
    /** Messages keyed by request key (`isbn13`, `seriesNumber`, `titleLocked`, ...) or group. */
    readonly fieldErrors: Readonly<Record<string, readonly string[]>>,
    /** Messages that name no known field. */
    readonly generalErrors: readonly string[],
  ) {
    super(source.code, source.message, source.status, source.details);
    this.name = 'MetadataError';
  }

  get isValidation(): boolean {
    return this.code === 'VALIDATION_FAILED';
  }

  /** Every message for a group: its own key plus each value key it spans (series, isbn). */
  errorsFor(group: MetadataGroup): string[] {
    const out: string[] = [];
    for (const [key, messages] of Object.entries(this.fieldErrors)) {
      if (fieldGroup(key) === group) out.push(...messages);
    }
    return out;
  }
}

/** The group a request key belongs to (`seriesNumber` -> `series`, `isbnLocked` -> `isbn`), or null. */
export function fieldGroup(key: string): MetadataGroup | null {
  if (key in METADATA_VALUE_GROUP) {
    return METADATA_VALUE_GROUP[key as keyof typeof METADATA_VALUE_GROUP];
  }
  const bare = key.endsWith('Locked') ? key.slice(0, -'Locked'.length) : key;
  return (METADATA_GROUPS as readonly string[]).includes(bare) ? (bare as MetadataGroup) : null;
}

/**
 * Splits `details` into per-field and general messages.
 *
 * The server sends an array of strings whose field, when there is one, leads
 * as `field: message` (the convention every handler uses today); an object
 * keyed by field and an array of `{field, message}` are accepted too, the same
 * tolerance `app-error-banner` applies, so the form never mislabels a message.
 */
export function splitDetails(details: unknown): {
  fieldErrors: Record<string, string[]>;
  generalErrors: string[];
} {
  const fieldErrors: Record<string, string[]> = {};
  const generalErrors: string[] = [];
  const add = (field: string | null, message: string) => {
    if (field && fieldGroup(field)) (fieldErrors[field] ??= []).push(message);
    else generalErrors.push(message);
  };

  if (Array.isArray(details)) {
    for (const item of details) {
      if (typeof item === 'string') {
        const match = /^\s*([A-Za-z][\w]*)\s*:\s*(.+)$/s.exec(item);
        if (match && fieldGroup(match[1])) add(match[1], match[2].trim());
        else add(null, item);
      } else if (item && typeof item === 'object') {
        const { field, message } = item as { field?: unknown; message?: unknown };
        if (typeof message === 'string') add(typeof field === 'string' ? field : null, message);
      }
    }
  } else if (details && typeof details === 'object') {
    for (const [field, value] of Object.entries(details as Record<string, unknown>)) {
      const messages = Array.isArray(value) ? value : [value];
      for (const message of messages) {
        if (typeof message === 'string') add(field, message);
      }
    }
  }
  return { fieldErrors, generalErrors };
}

/** Wraps any error as a MetadataError; non-API errors pass through untouched. */
export function toMetadataError(error: unknown): unknown {
  if (error instanceof MetadataError || !(error instanceof ApiError)) return error;
  const { fieldErrors, generalErrors } = splitDetails(error.details);
  return new MetadataError(error, fieldErrors, generalErrors);
}

/** Single-book metadata edits (`/books/{id}/metadata`). Stateless. */
@Injectable({ providedIn: 'root' })
export class MetadataService {
  private readonly api = inject(Api);

  /**
   * Partial update: send only changed keys and lock changes. Resolves with the
   * full book resource; rejects with a MetadataError.
   */
  update(bookId: number, request: MetadataUpdateRequest): Observable<Book> {
    return this.api
      .put<Book>(`/books/${bookId}/metadata`, request)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  /** Uploads an image (multipart field `file`). The cover becomes MANUAL and locked. */
  uploadCover(bookId: number, file: File): Observable<CoverUpdated> {
    const form = new FormData();
    form.append('file', file, file.name);
    return this.api
      .post<CoverUpdated>(`/books/${bookId}/cover`, form)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  /** The server fetches `url` (SSRF-guarded). The cover becomes MANUAL and locked. */
  fetchCover(bookId: number, url: string): Observable<CoverUpdated> {
    return this.api
      .post<CoverUpdated>(`/books/${bookId}/cover/fetch`, { url })
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  /** Renders the deterministic title/author cover. MANUAL and locked. */
  generateCover(bookId: number): Observable<CoverUpdated> {
    return this.api
      .post<CoverUpdated>(`/books/${bookId}/cover/generate`)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  /** Provider candidates for the book; `request` overrides the query built from the book. Read-only. */
  candidates(bookId: number, request: CandidatesRequest = {}): Observable<CandidatesResponse> {
    return this.api
      .post<CandidatesResponse>(`/books/${bookId}/metadata/candidates`, request)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  /** The server re-fetches the candidate's cover through the adapter; provenance PROVIDER, not locked. */
  fetchProviderCover(bookId: number, request: ProviderCoverRequest): Observable<CoverUpdated> {
    return this.api
      .post<CoverUpdated>(`/books/${bookId}/cover/fetch`, request)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }

  /** Bulk edit of up to 500 books, all or nothing (CAN_BULK_EDIT). Rejects with a MetadataError. */
  bulkEdit(request: BulkEditRequest): Observable<BulkEditResult> {
    return this.api
      .post<BulkEditResult>('/books/metadata/bulk-edit', request)
      .pipe(catchError((error: unknown) => throwError(() => toMetadataError(error))));
  }
}
