/**
 * Wire types.
 *
 * Transcribed from api-structure.md, which is the contract of record (§0.2).
 * Three rules from §1 govern everything here and each is a class of silent
 * breakage if ignored:
 *
 *  1. camelCase, matching the server's tags exactly.
 *  2. A nullable field is `T | null`, never `T | undefined` — the server emits
 *     an explicit null and the templates bind to the key.
 *  3. Timestamps are RFC 3339 strings in UTC with a Z suffix. They stay strings
 *     until something needs a Date, so nothing re-serializes them in a local
 *     zone by accident.
 */

import type {
  FieldSources,
  MetadataErrorCode,
  MetadataLocks,
  MetadataSettings,
  MetadataSettingsUpdate,
} from './metadata.types';
import type { ArchiveApiErrorCode, ArchiveHealth } from './archives.types';
import type { DuplicateApiErrorCode, DuplicateHealth } from './duplicates.types';

export type {
  ArchiveApiErrorCode,
  ArchiveErrorCode,
  ArchiveHealth,
  ArchiveHealthItem,
  ArchiveStatus,
} from './archives.types';

/** The pagination envelope (§4). Every paginated endpoint returns exactly this. */
export interface Page<T> {
  content: T[];
  totalElements: number;
  totalPages: number;
  /** Zero-based, matching Spring. */
  number: number;
  size: number;
  first: boolean;
  last: boolean;
  numberOfElements: number;
  empty: boolean;
  sort: { sorted: boolean; unsorted: boolean; empty: boolean };
}

/** The error body (§5). `details` is always present, null when empty. */
export interface ApiErrorBody {
  code: ApiErrorCode;
  message: string;
  status: number;
  timestamp: string;
  path: string;
  details: unknown;
}

export type ApiErrorCode =
  | 'VALIDATION_FAILED'
  | 'INVALID_SORT_FIELD'
  | 'UNAUTHORIZED'
  | 'TOKEN_EXPIRED'
  | 'REFRESH_TOKEN_INVALID'
  | 'FORBIDDEN'
  | 'LIBRARY_ACCESS_DENIED'
  | 'ENDPOINT_NOT_FOUND'
  | 'BOOK_NOT_FOUND'
  | 'LIBRARY_NOT_FOUND'
  | 'USER_NOT_FOUND'
  | 'TASK_NOT_FOUND'
  | 'AUTHOR_NOT_FOUND'
  | 'SERIES_NOT_FOUND'
  | 'FILE_NOT_FOUND'
  | 'USERNAME_TAKEN'
  | 'LIBRARY_NAME_TAKEN'
  | 'LIBRARY_PATH_NOT_ACCESSIBLE'
  | 'SCAN_ALREADY_RUNNING'
  | 'AUDIT_VERIFY_ALREADY_RUNNING'
  | 'SETUP_ALREADY_COMPLETED'
  | 'PATH_OUTSIDE_ROOT'
  | 'STORAGE_READ_ONLY'
  | 'RATE_LIMITED'
  | 'INTERNAL_ERROR'
  | MetadataErrorCode
  | ArchiveApiErrorCode
  | DuplicateApiErrorCode;

// ---------------------------------------------------------------------------
// Auth and users
// ---------------------------------------------------------------------------

export interface TokenResponse {
  accessToken: string;
  refreshToken: string;
  tokenType: string;
  expiresIn: number;
}

export interface SetupStatus {
  completed: boolean;
}

export interface PublicSettings {
  appName: string;
  setupCompleted: boolean;
  authMethods: string[];
  version: string;
}

/**
 * The permission set (§7.1). Every capability is a key even when false: the
 * settings screen binds checkboxes to them, and a missing key renders as a box
 * that cannot be checked.
 */
export const PERMISSIONS = [
  'CAN_UPLOAD',
  'CAN_DOWNLOAD',
  'CAN_EDIT_METADATA',
  'CAN_MANAGE_LIBRARY',
  'CAN_DELETE_BOOK',
  'CAN_EMAIL_BOOK',
  'CAN_ACCESS_BOOKDROP',
  'CAN_SYNC_KOBO',
  'CAN_SYNC_KOREADER',
  'CAN_VIEW_STATS',
  'CAN_MANAGE_TASKS',
  'CAN_MANAGE_FONTS',
  'CAN_MANAGE_ICONS',
  'CAN_BULK_EDIT',
  'CAN_BULK_DELETE',
  'CAN_BULK_METADATA_REFRESH',
  'CAN_BULK_EMAIL',
  'CAN_BULK_SHELF_ASSIGN',
  'CAN_BULK_MOVE_FILES',
] as const;

export type Permission = (typeof PERMISSIONS)[number];

/**
 * Capabilities the thin MVP actually gates a route on. The rest are carried so
 * the wire shape is right from the start (§7.1) but have no screen yet.
 */
export const ACTIVE_PERMISSIONS: readonly Permission[] = [
  'CAN_DOWNLOAD',
  'CAN_MANAGE_LIBRARY',
  'CAN_DELETE_BOOK',
  'CAN_MANAGE_TASKS',
];

export interface User {
  id: number;
  username: string;
  email: string | null;
  admin: boolean;
  permissions: Record<Permission, boolean>;
  libraryIds: number[];
  createdAt: string;
  updatedAt: string;
}

export interface CreateUserRequest {
  username: string;
  password: string;
  email: string | null;
  admin: boolean;
  permissions: Partial<Record<Permission, boolean>>;
  libraryIds: number[];
}

export interface UpdateUserRequest {
  email: string | null;
  admin: boolean | null;
  permissions: Partial<Record<Permission, boolean>> | null;
  libraryIds: number[] | null;
}

export interface ChangePasswordRequest {
  currentPassword: string | null;
  newPassword: string;
}

// ---------------------------------------------------------------------------
// Libraries
// ---------------------------------------------------------------------------

export type OrganizationMode = 'BOOK_PER_FILE' | 'BOOK_PER_FOLDER' | 'AUTO_DETECT';

export const ORGANIZATION_MODES: readonly OrganizationMode[] = [
  'AUTO_DETECT',
  'BOOK_PER_FILE',
  'BOOK_PER_FOLDER',
];

export type FileType = 'PDF' | 'EPUB' | 'CBX' | 'FB2' | 'MOBI' | 'AZW3' | 'AUDIOBOOK';

/** Formats the thin MVP can extract metadata and a cover from. */
export const SUPPORTED_FORMATS: readonly FileType[] = ['EPUB', 'PDF', 'CBX'];

export interface LibraryPath {
  id: number;
  path: string;
}

export type WatchMode = 'AUTO' | 'POLL';

export const WATCH_MODES: readonly WatchMode[] = ['AUTO', 'POLL'];

/** Server minimum for the poll interval (A23) and its default. */
export const MIN_POLL_INTERVAL_SECONDS = 60;
export const DEFAULT_POLL_INTERVAL_SECONDS = 300;

export interface Library {
  id: number;
  name: string;
  paths: LibraryPath[];
  organizationMode: OrganizationMode;
  allowedFormats: FileType[];
  formatPriority: FileType[];
  watch: boolean;
  watchMode: WatchMode;
  pollIntervalSeconds: number;
  fileNamingPattern: string | null;
  /** Also index books inside .zip archives. */
  scanArchives: boolean;
  bookCount: number;
  createdAt: string;
}

export interface CreateLibraryRequest {
  name: string;
  paths: string[];
  organizationMode: OrganizationMode;
  allowedFormats: FileType[];
  formatPriority: FileType[];
  watch: boolean;
  /** Omitted leaves the stored value unchanged (A60). */
  watchMode?: WatchMode;
  pollIntervalSeconds?: number;
  fileNamingPattern: string | null;
  /** Omitted/null keeps the stored value on update, false on create. */
  scanArchives?: boolean | null;
}

export type UpdateLibraryRequest = Partial<CreateLibraryRequest>;

export interface PathHealth {
  path: string;
  exists: boolean;
  readable: boolean;
  writable: boolean;
}

/** `mechanism` is OFF, INOTIFY or POLL; `fallbackReason` e.g. INOTIFY_LIMIT, MASS_DISAPPEARANCE. */
export interface LibraryWatchHealth {
  enabled: boolean;
  mode: WatchMode;
  mechanism: string;
  fallbackReason: string | null;
}

export interface LibraryHealth {
  libraryId: number;
  reachable: boolean;
  paths: PathHealth[];
  bookCount: number;
  fileCount: number;
  filesByFormat: Record<string, number>;
  watch?: LibraryWatchHealth;
  archives: ArchiveHealth;
  /** Always present; zeros when there is nothing to review. */
  duplicates: DuplicateHealth;
}

export interface DirectoryEntry {
  name: string;
  path: string;
}

export interface DirectoryListing {
  path: string;
  parent: string | null;
  directories: DirectoryEntry[];
}

// ---------------------------------------------------------------------------
// Books
// ---------------------------------------------------------------------------

/**
 * The book's metadata. The lock booleans (`<group>Locked`, `allLocked`),
 * `fieldSources`, `metadataMatchScore` and `externalIds` are always present on
 * the wire (metadata-rest.md); see metadata.types.ts for their vocabulary.
 */
export type BookMetadata = BookMetadataValues &
  MetadataLocks & {
    /** Where each group's value came from; null for an empty group. */
    fieldSources: FieldSources;
    /** 0..100 identity agreement with the best provider match; null when never enriched. */
    metadataMatchScore: number | null;
    /** Provider id to that provider's id for this book; `{}` when none. */
    externalIds: Record<string, string>;
  };

export interface BookMetadataValues {
  title: string;
  subtitle: string | null;
  authors: string[];
  description: string | null;
  publisher: string | null;
  publishedDate: string | null;
  seriesName: string | null;
  seriesNumber: number | null;
  seriesTotal: number | null;
  isbn10: string | null;
  isbn13: string | null;
  pageCount: number | null;
  language: string | null;
  categories: string[];
  tags: string[];
  coverUpdatedAt: string | null;
}

export interface BookFile {
  id: number;
  fileName: string;
  fileSubPath: string;
  fileType: FileType;
  sizeBytes: number;
  primary: boolean;
  /** True when the file is DRM-protected; it may not open in every reader. Download is unaffected. */
  drmProtected: boolean;
  /** Path of the entry inside the ZIP (`fileSubPath` is the zip itself); null for a loose file. */
  archiveEntryPath: string | null;
}

/** A book is a work, not a file: one entry, one or more files. */
/** The caller's own reading status; UNREAD when they have no row. Uppercase on the wire. */
export type ReadStatus = 'UNREAD' | 'READING' | 'READ';

export interface ReadStatusResult {
  bookId: number;
  status: ReadStatus;
  updatedAt: string;
}

export interface Book {
  id: number;
  libraryId: number;
  metadata: BookMetadata;
  files: BookFile[];
  deleted: boolean;
  addedAt: string;
  readStatus: ReadStatus;
  /** Non-deleted copies hidden under this book; always present, 0 by default. */
  hiddenCopyCount: number;
}

export interface Author {
  id: number;
  name: string;
  bookCount: number;
}

/** Derived from metadata rather than stored, so it is keyed by name (§12.7). */
export interface Series {
  name: string;
  bookCount: number;
  total: number | null;
}

export interface MediaToken {
  token: string;
  expiresIn: number;
}

// ---------------------------------------------------------------------------
// Tasks
// ---------------------------------------------------------------------------

export type TaskStatus = 'QUEUED' | 'RUNNING' | 'COMPLETED' | 'FAILED' | 'CANCELLED';

export interface TaskProgress {
  processed: number;
  total: number;
  currentFile: string;
}

export interface Task {
  id: string;
  type: string;
  status: TaskStatus;
  libraryId: number | null;
  progress: TaskProgress;
  startedAt: string;
  finishedAt: string | null;
  error: string | null;
}

/** One audit log entry (GET /audit-logs). */
export interface AuditLogEntry {
  id: number;
  occurredAt: string;
  action: string;
  actor: string;
  remoteAddress: string;
  details: Record<string, unknown>;
}

/** Sortable audit fields, whitelisted server-side. */
export type AuditSortField = 'occurredAt' | 'action' | 'actor';

export interface AuditQuery {
  /** Repeatable: sent as `action=A&action=B`. */
  action?: string[];
  actor?: string;
  /** RFC 3339, inclusive. */
  from?: string;
  /** RFC 3339, exclusive. */
  to?: string;
  page?: number;
  size?: number;
  sort?: `${AuditSortField},${'asc' | 'desc'}`;
}

export function isTerminal(status: TaskStatus): boolean {
  return status === 'COMPLETED' || status === 'FAILED' || status === 'CANCELLED';
}

// ---------------------------------------------------------------------------
// Query parameters
// ---------------------------------------------------------------------------

/** Sortable book fields, whitelisted server-side (§4). */
export const BOOK_SORT_FIELDS = [
  'title',
  'addedAt',
  'updatedAt',
  'seriesName',
  'seriesNumber',
  'publisher',
  'pageCount',
  'language',
  'metadataMatchScore',
] as const;

export type BookSortField = (typeof BOOK_SORT_FIELDS)[number];

export interface BookQuery {
  page?: number;
  size?: number;
  sort?: string;
  libraryId?: number[];
  author?: string[];
  series?: string[];
  category?: string[];
  language?: string[];
  format?: FileType[];
  readStatus?: ReadStatus[];
  search?: string;
  /** Books whose match score is not null and <= this (never-enriched books excluded, A14). */
  matchScoreMax?: number;
}

/**
 * The administrator's settings resource (§7.6).
 *
 * `runtime` is reported, never sent back: those values come from environment
 * variables and no request can change them. That is why the update request
 * below has no runtime member — sending one is a 400, not a silent no-op.
 */
export interface AppSettings {
  appName: string;
  defaultPageSize: number;
  /** Always present from the server (feature 004); optional here so older fixtures still type. */
  metadata?: MetadataSettings;
  runtime: AppRuntime;
}

export interface AppRuntime {
  version: string;
  /** Safe mode: every file write, move, and reorganization is refused. */
  readOnlyStorage: boolean;
  libraryRoot: string;
  importRoot: string;
}

/** A partial update: omitted fields keep their stored value (§7.6). */
export interface UpdateSettingsRequest {
  appName?: string;
  defaultPageSize?: number;
  metadata?: MetadataSettingsUpdate;
}
