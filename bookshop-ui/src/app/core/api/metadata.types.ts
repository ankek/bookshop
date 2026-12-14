/**
 * Metadata wire types (specs/004-metadata/contracts/metadata-rest.md).
 *
 * The 13 lock groups and their order mirror `metadata.Groups()` in the server
 * registry: a group is the unit of locking and provenance, and one group can
 * span several value keys (`series` covers name, number and total; `isbn`
 * covers both ISBNs). Same rules as types.ts: camelCase, `T | null` for
 * nullable fields, strings for timestamps.
 */

/** The lock groups in wire order. */
export const METADATA_GROUPS = [
  'title',
  'subtitle',
  'authors',
  'description',
  'publisher',
  'publishedDate',
  'series',
  'isbn',
  'pageCount',
  'language',
  'categories',
  'tags',
  'cover',
] as const;

export type MetadataGroup = (typeof METADATA_GROUPS)[number];

/** `titleLocked`, `seriesLocked`, ... */
export type MetadataLockKey = `${MetadataGroup}Locked`;

export function lockKey(group: MetadataGroup): MetadataLockKey {
  return `${group}Locked`;
}

/** The 13 per-group lock booleans plus `allLocked`, as carried in the book's `metadata`. */
export type MetadataLocks = { [K in MetadataLockKey]: boolean } & { allLocked: boolean };

/**
 * Where a stored value came from. `GENERATED` only ever appears on `cover`;
 * `PROVIDER:<id>` names the metadata provider (`openlibrary`, `googlebooks`).
 */
export type FieldSource = 'EMBEDDED' | 'MANUAL' | 'GENERATED' | `PROVIDER:${string}`;

/** One entry per group; null when the group is empty. */
export type FieldSources = Record<MetadataGroup, FieldSource | null>;

export type ProvenanceKind = 'embedded' | 'manual' | 'generated' | 'provider' | 'unknown';

export interface Provenance {
  kind: ProvenanceKind;
  /** Provider id for `provider`, otherwise null. */
  providerId: string | null;
}

/**
 * Parses a `fieldSources` value. Null (an empty group) gives null; a string
 * the client does not recognise gives `unknown` rather than throwing, so a
 * newer server never breaks the page.
 */
export function parseProvenance(source: string | null | undefined): Provenance | null {
  if (source === null || source === undefined || source === '') return null;
  switch (source) {
    case 'EMBEDDED':
      return { kind: 'embedded', providerId: null };
    case 'MANUAL':
      return { kind: 'manual', providerId: null };
    case 'GENERATED':
      return { kind: 'generated', providerId: null };
  }
  const id = source.startsWith('PROVIDER:') ? source.slice('PROVIDER:'.length) : '';
  if (id && !/[:\s]/.test(id)) return { kind: 'provider', providerId: id };
  return { kind: 'unknown', providerId: null };
}

/** The value keys `PUT /books/{id}/metadata` accepts, and the group each belongs to. */
export const METADATA_VALUE_GROUP = {
  title: 'title',
  subtitle: 'subtitle',
  authors: 'authors',
  description: 'description',
  publisher: 'publisher',
  publishedDate: 'publishedDate',
  seriesName: 'series',
  seriesNumber: 'series',
  seriesTotal: 'series',
  isbn10: 'isbn',
  isbn13: 'isbn',
  pageCount: 'pageCount',
  language: 'language',
  categories: 'categories',
  tags: 'tags',
} as const satisfies Record<string, MetadataGroup>;

export type MetadataValueKey = keyof typeof METADATA_VALUE_GROUP;

/** Marks a candidate apply: values get `PROVIDER:<provider>` provenance and are not auto-locked. */
export interface MetadataSource {
  provider: string;
  externalId: string;
}

/**
 * `PUT /books/{id}/metadata`. Every key is optional: absent keeps the stored
 * value, `null` clears it (`title` cannot be cleared). Lock keys toggle locks
 * without touching values. Read-only keys (`fieldSources`, `allLocked`,
 * `metadataMatchScore`, `externalIds`, `coverUpdatedAt`) are a 400 and so are
 * not representable here.
 */
export type MetadataUpdateRequest = {
  title?: string;
  subtitle?: string | null;
  authors?: string[] | null;
  description?: string | null;
  publisher?: string | null;
  publishedDate?: string | null;
  seriesName?: string | null;
  seriesNumber?: number | null;
  seriesTotal?: number | null;
  isbn10?: string | null;
  isbn13?: string | null;
  pageCount?: number | null;
  language?: string | null;
  categories?: string[] | null;
  tags?: string[] | null;
  source?: MetadataSource;
} & { [K in MetadataLockKey]?: boolean };

/** Error codes the metadata routes add to the shared set. */
export const METADATA_ERROR_CODES = [
  'METADATA_REFRESH_ALREADY_RUNNING',
  'PROPOSAL_NOT_FOUND',
  'PROVIDER_NOT_FOUND',
  'COVER_INVALID_IMAGE',
  'COVER_FETCH_FAILED',
  'COVER_URL_FORBIDDEN',
  'BULK_LIMIT_EXCEEDED',
] as const;

export type MetadataErrorCode = (typeof METADATA_ERROR_CODES)[number];

/** Response of the three cover routes (`POST /books/{id}/cover[/fetch|/generate]`). */
export interface CoverUpdated {
  bookId: number;
  coverUpdatedAt: string | null;
}

/** Below this match score a book counts as "low confidence" (list chip, `matchScoreMax=59`; A14, A87). */
export const LOW_CONFIDENCE_BELOW = 60;

/** Body of `POST /books/{id}/metadata/candidates`; every key optional (absent = built from the book). */
export interface CandidatesRequest {
  isbn?: string;
  title?: string;
  author?: string;
  providers?: string[];
}

export type CandidateProviderState = 'OK' | 'NO_RESULTS' | 'UNAVAILABLE' | 'DISABLED';

export interface CandidateProviderStatus {
  id: string;
  status: CandidateProviderState;
  /** Short code or text; never a URL or key (A72). */
  error: string | null;
}

/** A provider record's values, keyed like the book's metadata. `publishedDate` is an RFC 3339 instant. */
export interface CandidateMetadata {
  title: string | null;
  subtitle: string | null;
  authors: string[] | null;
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
  categories: string[] | null;
}

export interface MetadataCandidate {
  provider: string;
  externalId: string;
  matchScore: number;
  metadata: CandidateMetadata;
  /** https URL on the adapter's cover-host allowlist, or null. */
  coverUrl: string | null;
}

export interface CandidatesResponse {
  bookId: number;
  query: { isbn: string | null; title: string | null; authors: string[] | null };
  providers: CandidateProviderStatus[];
  candidates: MetadataCandidate[];
}

/** `POST /books/{id}/cover/fetch` with a provider candidate (A28: PROVIDER provenance, not locked). */
export interface ProviderCoverRequest {
  provider: string;
  externalId: string;
}

/** Refresh modes (`POST /metadata/refresh`). */
export type RefreshMode = 'FILL_GAPS' | 'OVERWRITE';

/**
 * Body of `POST /metadata/refresh`: exactly one of `bookIds` / `libraryId`.
 * `review` defaults server-side to true for OVERWRITE and false for FILL_GAPS.
 */
export interface RefreshRequest {
  bookIds?: number[];
  libraryId?: number;
  mode: RefreshMode;
  review?: boolean;
  fieldPriority?: Record<string, string[]>;
  generateMissingCovers?: boolean;
}

/** The task `type` of a refresh run. */
export const REFRESH_TASK_TYPE = 'METADATA_REFRESH';

export const REFRESH_OUTCOMES = [
  'PENDING',
  'APPLIED',
  'PROPOSED',
  'UNCHANGED',
  'SKIPPED_LOCKED',
  'NO_MATCH',
  'PROVIDER_UNAVAILABLE',
  'FAILED',
] as const;

export type RefreshOutcome = (typeof REFRESH_OUTCOMES)[number];

/** `GET /metadata/refresh/{taskId}/summary`; all eight outcome keys are always present. */
export interface RefreshSummary {
  taskId: string;
  total: number;
  outcomes: Record<RefreshOutcome, number>;
}

export interface ProposalField {
  /** Lock group, e.g. `authors`, `series`, `cover`. */
  field: string;
  current: unknown;
  proposed: unknown;
  /** Provenance of the current value (`MANUAL`, `PROVIDER`, `EMBEDDED`, ...) or null. */
  currentSource: string | null;
}

export interface Proposal {
  id: string;
  bookId: number;
  title: string;
  /** Null when the run's task was deleted. */
  taskId: string | null;
  provider: string;
  externalId: string;
  matchScore: number;
  createdAt: string;
  expiresAt: string;
  fields: ProposalField[];
  coverUrl: string | null;
}

export type ProposalSortField = 'matchScore' | 'createdAt' | 'title';

export interface ProposalQuery {
  libraryId?: number;
  taskId?: string;
  minScore?: number;
  maxScore?: number;
  sort?: ProposalSortField;
  direction?: 'asc' | 'desc';
  page?: number;
  size?: number;
}

export type ProposalSkipReason = 'LOCKED' | 'CHANGED' | 'EXPIRED' | 'NOT_SELECTED';

/** `POST /metadata/proposals/apply`: chosen proposals (optionally a field subset) or everything at/above a score. */
export type ProposalApplyRequest =
  | { items: { id: string; fields?: string[] }[] }
  | { all: true; minScore: number; libraryId?: number };

export interface ProposalApplyResult {
  id: string;
  bookId: number;
  applied: string[];
  skipped: { field: string; reason: ProposalSkipReason }[];
}

export interface ProposalApplyResponse {
  results: ProposalApplyResult[];
  /** Pending proposals an `all` call left unprocessed; repeat until 0. */
  remaining: number;
}

export type ProposalRejectRequest =
  { ids: string[] } | { all: true; maxScore?: number; libraryId?: number };

export interface ProposalRejectResponse {
  rejected: number;
}

/** Hard server limit for `POST /books/metadata/bulk-edit` (A92). */
export const BULK_EDIT_LIMIT = 500;

/** The list groups bulk edit can add to or remove from. */
export const BULK_LIST_GROUPS = ['authors', 'categories', 'tags'] as const;
export type BulkListGroup = (typeof BULK_LIST_GROUPS)[number];

/**
 * `POST /books/metadata/bulk-edit` (T043, A91). `set` and `add`/`remove` never
 * target the same group; a value must not be in both `add` and `remove`; at
 * least one block is non-empty.
 */
export interface BulkEditRequest {
  bookIds: number[];
  set?: Partial<
    Record<
      | 'subtitle'
      | 'description'
      | 'publisher'
      | 'publishedDate'
      | 'seriesName'
      | 'language'
      | 'pageCount',
      string | number | null
    >
  >;
  add?: Partial<Record<BulkListGroup, string[]>>;
  remove?: Partial<Record<BulkListGroup, string[]>>;
  locks?: { [K in MetadataLockKey]?: boolean };
}

export interface BulkEditResult {
  updated: number;
}

// --- Settings > Metadata and provider status (settings-providers.md) -------------------

/** Replace mode used as the default for edits that offer a choice. */
export type ReplaceMode = 'FILL_GAPS' | 'OVERWRITE';

/** One provider's stored configuration. The API key is never returned; only `apiKeySet`. */
export interface MetadataProviderSettings {
  id: string;
  enabled: boolean;
  rateLimitPerSec: number;
  apiKeySet: boolean;
}

/** Provider ids in preference order, per field group. All 13 groups are always present. */
export type FieldPriority = Record<MetadataGroup, string[]>;

/** The `metadata` block of `GET /settings`. */
export interface MetadataSettings {
  providers: MetadataProviderSettings[];
  fieldPriority: FieldPriority;
  autoEnrichNewBooks: boolean;
  /** 50-100. */
  autoApplyThreshold: number;
  defaultReplaceMode: ReplaceMode;
}

/**
 * One entry of `metadata.providers` in a PUT. `apiKey` is write-only: a string sets the key,
 * `""` clears it, absent leaves it alone.
 */
export interface MetadataProviderUpdate {
  id: string;
  enabled?: boolean;
  rateLimitPerSec?: number;
  apiKey?: string;
}

/** The `metadata` block of a partial `PUT /settings`. */
export interface MetadataSettingsUpdate {
  providers?: MetadataProviderUpdate[];
  fieldPriority?: Partial<FieldPriority>;
  autoEnrichNewBooks?: boolean;
  autoApplyThreshold?: number;
  defaultReplaceMode?: ReplaceMode;
}

export type ProviderCircuit = 'CLOSED' | 'OPEN';

/** One entry of `GET /metadata/providers` (ADMIN). Counts cover the last 24 h and reset on restart. */
export interface ProviderHealth {
  id: string;
  enabled: boolean;
  circuit: ProviderCircuit;
  lastSuccessAt: string | null;
  lastErrorAt: string | null;
  /** Short code or message; never a URL or key. */
  lastError: string | null;
  requests24h: number;
  failures24h: number;
}
