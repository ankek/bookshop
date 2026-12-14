/**
 * ZIP archive wire types (specs/005-zip-archive-support/contracts/wire.md).
 * Same rules as types.ts: camelCase, `T | null` for nullable fields.
 */

/** Per-archive failure reason in the health list; `null` on the wire for an OK archive. */
export type ArchiveErrorCode = 'CORRUPT' | 'TOO_MANY_ENTRIES' | 'TIMEOUT' | 'IO_ERROR';

export type ArchiveStatus = 'OK' | 'UNREADABLE';

export interface ArchiveHealthItem {
  subPath: string;
  status: ArchiveStatus;
  errorCode: ArchiveErrorCode | null;
  skipped: number;
  encrypted: number;
}

/** Always present on LibraryHealth; zeros and `[]` when there are no archives or the flag is off. */
export interface ArchiveHealth {
  count: number;
  unreadable: number;
  encryptedEntries: number;
  skippedEntries: number;
  /** At most 50, ordered by subPath. */
  items: ArchiveHealthItem[];
}

/** `ApiError.code` values the archive feature adds. */
export type ArchiveApiErrorCode = 'ARCHIVE_ENTRY_NOT_DELETABLE' | 'SERVICE_UNAVAILABLE';

/** Minimal shape so this file needs no import from api.ts (which imports types.ts). */
interface CodedError {
  readonly code: string;
  readonly status: number;
}

/** 409: a file of the book lives inside a ZIP, so "also delete files" is refused (nothing was removed). */
export function isArchiveEntryNotDeletable(error: unknown): boolean {
  const e = error as Partial<CodedError> | null;
  return !!e && e.status === 409 && e.code === 'ARCHIVE_ENTRY_NOT_DELETABLE';
}

/** 503: too many concurrent archive-entry streams; retry shortly (Retry-After: 2). */
export function isServiceBusy(error: unknown): boolean {
  const e = error as Partial<CodedError> | null;
  return !!e && e.status === 503;
}
