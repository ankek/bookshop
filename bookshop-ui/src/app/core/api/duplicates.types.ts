import type { BookFile } from './types';

/**
 * Wire types of the duplicate-review endpoints. The Go DTOs
 * (bookshop-api/internal/api/dto) are the truth where specs/.../wire.md
 * differs: list pages are ZERO-based with envelope {items, page, size, total}
 * (A38), the file download route ends in `/download` (A46).
 */

export type DuplicateView = 'candidates' | 'hidden' | 'dismissed';
export type DuplicateConfidenceFilter = 'all' | 'high' | 'low';
export type DuplicateConfidence = 'HIGH' | 'LOW';
export type DuplicateReason = 'ISBN13' | 'TITLE_AUTHORS';

/** Server page-size cap and default (A38). */
export const DUPLICATES_MAX_PAGE_SIZE = 100;
export const DUPLICATES_DEFAULT_PAGE_SIZE = 25;
/** Cap on hide groups and on the flat id lists of unhide/dismiss/undismiss (A43). */
export const DUPLICATES_MAX_REQUEST_IDS = 500;

export interface DuplicateQuery {
  view?: DuplicateView;
  confidence?: DuplicateConfidenceFilter;
  /** Zero-based. */
  page?: number;
  size?: number;
}

export interface DuplicateMember {
  bookId: number;
  title: string;
  authors: string[];
  seriesNumber: string | null;
  language: string | null;
  fileType: string;
  sizeBytes: number;
  inArchive: boolean;
  archiveName: string | null;
  drm: boolean;
  isbn13: string | null;
  reasons: DuplicateReason[];
  differentIsbn: boolean;
  hidden: boolean;
  readStatusCount: number;
  coverUrl: string | null;
}

export interface DuplicateGroup {
  /** Stable: the same members always yield the same id. */
  id: string;
  confidence: DuplicateConfidence;
  /** The existing keeper when there is one. */
  suggestedKeeperId: number;
  keeperId: number | null;
  keeperDeleted: boolean;
  members: DuplicateMember[];
  hiddenCount: number;
}

export interface DuplicatePage {
  items: DuplicateGroup[];
  /** Zero-based. */
  page: number;
  size: number;
  total: number;
}

export interface DuplicateHideGroup {
  keeperId: number;
  bookIds: number[];
}

export interface DuplicateHideRequest {
  groups: DuplicateHideGroup[];
}

export interface DuplicateIdsRequest {
  bookIds: number[];
}

/** Outcome of hide, unhide (`hidden` = number unhidden) and keeper change. */
export interface DuplicateHideResult {
  hidden: number;
  unchanged: number;
  groups: number;
  hiddenIds: number[];
}

export interface DuplicatePairsResult {
  pairs: number;
}

export interface BookCopy {
  bookId: number;
  title: string;
  authors: string[];
  fileType: string;
  sizeBytes: number;
  inArchive: boolean;
  archiveName: string | null;
  drm: boolean;
  files: BookFile[];
}

export interface BookCopiesResponse {
  items: BookCopy[];
}

/** Always present on LibraryHealth, zeros when there is nothing to review. */
export interface DuplicateHealth {
  candidateGroups: number;
  candidateBooks: number;
  hiddenBooks: number;
}

/** Error codes the duplicate endpoints add (VALIDATION_FAILED, FORBIDDEN, BOOK_NOT_FOUND are reused). */
export type DuplicateApiErrorCode = 'DUPLICATE_KEEPER_INVALID' | 'DUPLICATE_STATE_CONFLICT';
