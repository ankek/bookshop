// Package dto holds the wire types.
//
// FROZEN BY C5. Three rules, each of which is a class of silent client
// breakage (api-structure.md §1):
//
//  1. Every exported field carries an explicit JSON tag. Go would emit `Title`
//     where Jackson emitted `title`; one missing tag is a broken client, and it
//     fails at runtime rather than at compile time. Enforced by
//     TestEveryExportedFieldHasJSONTag.
//
//  2. No reflexive omitempty. Jackson ran with fail-on-null-for-primitives:
//     false and emitted explicit null and 0. omitempty drops both. Pointers are
//     used where null is meaningful; plain zero values where the field is
//     always present.
//
//  3. Wire names may disagree with internal names, and the wire wins.
package dto

// ---------------------------------------------------------------------------
// Auth
// ---------------------------------------------------------------------------

// LoginRequest is the body of POST /api/v1/auth/login.
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// TokenResponse is returned by login and refresh.
type TokenResponse struct {
	AccessToken  string `json:"accessToken"`
	RefreshToken string `json:"refreshToken"`
	TokenType    string `json:"tokenType"`
	ExpiresIn    int64  `json:"expiresIn"`
}

// RefreshRequest is the body of POST /api/v1/auth/refresh.
type RefreshRequest struct {
	RefreshToken string `json:"refreshToken"`
}

// SetupRequest creates the administrator on first run.
type SetupRequest struct {
	Username string  `json:"username"`
	Password string  `json:"password"`
	Email    *string `json:"email"`
}

// SetupStatus reports whether first-run setup has completed.
type SetupStatus struct {
	Completed bool `json:"completed"`
}

// HealthResponse is the public healthcheck body.
type HealthResponse struct {
	Status string `json:"status"`
}

// ---------------------------------------------------------------------------
// Users
// ---------------------------------------------------------------------------

// User is the user resource.
//
// Permissions is a complete map: every known capability appears as a key even
// when false, because the Angular settings screen binds checkboxes to them.
type User struct {
	ID          int64           `json:"id"`
	Username    string          `json:"username"`
	Email       *string         `json:"email"`
	Admin       bool            `json:"admin"`
	Permissions map[string]bool `json:"permissions"`
	LibraryIDs  []int64         `json:"libraryIds"`
	CreatedAt   Time            `json:"createdAt"`
	UpdatedAt   Time            `json:"updatedAt"`
}

// CreateUserRequest creates an account. Responds 204 with no body.
type CreateUserRequest struct {
	Username    string          `json:"username"`
	Password    string          `json:"password"`
	Email       *string         `json:"email"`
	Admin       bool            `json:"admin"`
	Permissions map[string]bool `json:"permissions"`
	LibraryIDs  []int64         `json:"libraryIds"`
}

// UpdateUserRequest edits an account. Nil fields are left unchanged.
type UpdateUserRequest struct {
	Email       *string         `json:"email"`
	Admin       *bool           `json:"admin"`
	Permissions map[string]bool `json:"permissions"`
	LibraryIDs  []int64         `json:"libraryIds"`
}

// ChangePasswordRequest changes a password. CurrentPassword is required when a
// user changes their own; an administrator resetting another user's omits it.
type ChangePasswordRequest struct {
	CurrentPassword *string `json:"currentPassword"`
	NewPassword     string  `json:"newPassword"`
}

// ---------------------------------------------------------------------------
// Libraries
// ---------------------------------------------------------------------------

// Library is the library resource.
type Library struct {
	ID                  int64         `json:"id"`
	Name                string        `json:"name"`
	Paths               []LibraryPath `json:"paths"`
	OrganizationMode    string        `json:"organizationMode"`
	AllowedFormats      []string      `json:"allowedFormats"`
	FormatPriority      []string      `json:"formatPriority"`
	Watch               bool          `json:"watch"`
	WatchMode           string        `json:"watchMode"`
	PollIntervalSeconds int32         `json:"pollIntervalSeconds"`
	FileNamingPattern   *string       `json:"fileNamingPattern"`
	// ScanArchives is true when the library indexes books inside zips.
	ScanArchives bool  `json:"scanArchives"`
	BookCount    int64 `json:"bookCount"`
	CreatedAt    Time  `json:"createdAt"`
}

// LibraryPath is one folder belonging to a library.
type LibraryPath struct {
	ID   int64  `json:"id"`
	Path string `json:"path"`
}

// CreateLibraryRequest creates a library.
type CreateLibraryRequest struct {
	Name                string   `json:"name"`
	Paths               []string `json:"paths"`
	OrganizationMode    string   `json:"organizationMode"`
	AllowedFormats      []string `json:"allowedFormats"`
	FormatPriority      []string `json:"formatPriority"`
	Watch               bool     `json:"watch"`
	WatchMode           *string  `json:"watchMode"`
	PollIntervalSeconds *int32   `json:"pollIntervalSeconds"`
	FileNamingPattern   *string  `json:"fileNamingPattern"`
	// ScanArchives omitted or null is false on create (A5).
	ScanArchives *bool `json:"scanArchives"`
}

// UpdateLibraryRequest edits a library. Nil fields are left unchanged.
type UpdateLibraryRequest struct {
	Name                *string  `json:"name"`
	Paths               []string `json:"paths"`
	OrganizationMode    *string  `json:"organizationMode"`
	AllowedFormats      []string `json:"allowedFormats"`
	FormatPriority      []string `json:"formatPriority"`
	Watch               *bool    `json:"watch"`
	WatchMode           *string  `json:"watchMode"`
	PollIntervalSeconds *int32   `json:"pollIntervalSeconds"`
	FileNamingPattern   *string  `json:"fileNamingPattern"`
	// ScanArchives omitted or null keeps the stored value (A5).
	ScanArchives *bool `json:"scanArchives"`
}

// LibraryHealth reports whether a library's folders are usable.
type LibraryHealth struct {
	LibraryID     int64            `json:"libraryId"`
	Reachable     bool             `json:"reachable"`
	Paths         []PathHealth     `json:"paths"`
	BookCount     int64            `json:"bookCount"`
	FileCount     int64            `json:"fileCount"`
	FilesByFormat map[string]int64 `json:"filesByFormat"`
	Watch         WatchHealth      `json:"watch"`
	// Archives is always present: zeros and an empty Items when the library
	// has no archives or the flag is off (A12).
	Archives ArchiveHealth `json:"archives"`
	// Duplicates is always present (zeros when there is nothing to review).
	Duplicates DuplicateHealth `json:"duplicates"`
}

// DuplicateHealth summarizes the library's duplicate state.
type DuplicateHealth struct {
	CandidateGroups int `json:"candidateGroups"`
	CandidateBooks  int `json:"candidateBooks"`
	HiddenBooks     int `json:"hiddenBooks"`
}

// DuplicateGroup is one group of likely duplicates in the review list.
type DuplicateGroup struct {
	// ID is stable: the same members always yield the same id.
	ID         string `json:"id"`
	Confidence string `json:"confidence"`
	// SuggestedKeeperID is the existing keeper when there is one.
	SuggestedKeeperID int64 `json:"suggestedKeeperId"`
	// KeeperID is the existing keeper, null when the group has none yet.
	KeeperID      *int64            `json:"keeperId"`
	KeeperDeleted bool              `json:"keeperDeleted"`
	Members       []DuplicateMember `json:"members"`
	HiddenCount   int               `json:"hiddenCount"`
}

// DuplicatePage is one page of the duplicate review list. Page is the 0-based
// page index (A38).
type DuplicatePage struct {
	Items []DuplicateGroup `json:"items"`
	Page  int              `json:"page"`
	Size  int              `json:"size"`
	Total int              `json:"total"`
}

// DuplicateMember is one book in a DuplicateGroup.
type DuplicateMember struct {
	BookID       int64    `json:"bookId"`
	Title        string   `json:"title"`
	Authors      []string `json:"authors"`
	SeriesNumber *string  `json:"seriesNumber"`
	Language     *string  `json:"language"`
	FileType     string   `json:"fileType"`
	SizeBytes    int64    `json:"sizeBytes"`
	InArchive    bool     `json:"inArchive"`
	ArchiveName  *string  `json:"archiveName"`
	DRM          bool     `json:"drm"`
	ISBN13       *string  `json:"isbn13"`
	// Reasons is "ISBN13" and/or "TITLE_AUTHORS".
	Reasons         []string `json:"reasons"`
	DifferentISBN   bool     `json:"differentIsbn"`
	Hidden          bool     `json:"hidden"`
	ReadStatusCount int      `json:"readStatusCount"`
	CoverURL        *string  `json:"coverUrl"`
}

// DuplicateHideResult is the outcome of a hide, unhide or keeper change.
type DuplicateHideResult struct {
	Hidden    int     `json:"hidden"`
	Unchanged int     `json:"unchanged"`
	Groups    int     `json:"groups"`
	HiddenIDs []int64 `json:"hiddenIds"`
}

// BookCopy is one hidden copy of a keeper with its files.
type BookCopy struct {
	BookID      int64      `json:"bookId"`
	Title       string     `json:"title"`
	Authors     []string   `json:"authors"`
	FileType    string     `json:"fileType"`
	SizeBytes   int64      `json:"sizeBytes"`
	InArchive   bool       `json:"inArchive"`
	ArchiveName *string    `json:"archiveName"`
	DRM         bool       `json:"drm"`
	Files       []BookFile `json:"files"`
}

// ArchiveHealth summarizes the library's zip archives.
type ArchiveHealth struct {
	Count            int                 `json:"count"`
	Unreadable       int                 `json:"unreadable"`
	EncryptedEntries int                 `json:"encryptedEntries"`
	SkippedEntries   int                 `json:"skippedEntries"`
	Items            []ArchiveHealthItem `json:"items"`
}

// ArchiveHealthItem is one archive that needs attention. ErrorCode is null
// for an OK archive that only has skipped or encrypted entries (A21).
type ArchiveHealthItem struct {
	SubPath   string  `json:"subPath"`
	Status    string  `json:"status"`
	ErrorCode *string `json:"errorCode"`
	Skipped   int     `json:"skipped"`
	Encrypted int     `json:"encrypted"`
}

// WatchHealth is the library watcher's state. Mechanism is INOTIFY, POLL or
// OFF; FallbackReason is null unless the watcher degraded or latched.
type WatchHealth struct {
	Enabled        bool    `json:"enabled"`
	Mode           string  `json:"mode"`
	Mechanism      string  `json:"mechanism"`
	FallbackReason *string `json:"fallbackReason"`
}

// PathHealth is one folder's status.
type PathHealth struct {
	Path     string `json:"path"`
	Exists   bool   `json:"exists"`
	Readable bool   `json:"readable"`
	Writable bool   `json:"writable"`
}

// DirectoryEntry is one row of the directory picker.
type DirectoryEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// DirectoryListing is the directory picker response. It is rooted at the
// content root and refuses to escape it.
type DirectoryListing struct {
	Path        string           `json:"path"`
	Parent      *string          `json:"parent"`
	Directories []DirectoryEntry `json:"directories"`
}

// ---------------------------------------------------------------------------
// Books
// ---------------------------------------------------------------------------

// Book is a logical work, not a file: the same title as EPUB and PDF is one
// Book with two entries in Files.
type Book struct {
	ID        int64        `json:"id"`
	LibraryID int64        `json:"libraryId"`
	Metadata  BookMetadata `json:"metadata"`
	Files     []BookFile   `json:"files"`
	Deleted   bool         `json:"deleted"`
	AddedAt   Time         `json:"addedAt"`
	// ReadStatus is the caller's own status: UNREAD, READING or READ.
	ReadStatus string `json:"readStatus"`
	// HiddenCopyCount is the number of non-deleted copies hidden under this
	// book; always present, 0 for a book that keeps none.
	HiddenCopyCount int `json:"hiddenCopyCount"`
}

// BookMetadata carries the descriptive fields.
//
// Every nullable field is a pointer so it serializes as an explicit null, as
// Jackson emitted. The Angular detail view binds to these keys.
type BookMetadata struct {
	Title          string   `json:"title"`
	Subtitle       *string  `json:"subtitle"`
	Authors        []string `json:"authors"`
	Description    *string  `json:"description"`
	Publisher      *string  `json:"publisher"`
	PublishedDate  *Time    `json:"publishedDate"`
	SeriesName     *string  `json:"seriesName"`
	SeriesNumber   *float64 `json:"seriesNumber"`
	SeriesTotal    *int32   `json:"seriesTotal"`
	ISBN10         *string  `json:"isbn10"`
	ISBN13         *string  `json:"isbn13"`
	PageCount      *int32   `json:"pageCount"`
	Language       *string  `json:"language"`
	Categories     []string `json:"categories"`
	Tags           []string `json:"tags"`
	CoverUpdatedAt *Time    `json:"coverUpdatedAt"`

	// One lock per lock group (M2, contracts/metadata-rest.md). Always present.
	TitleLocked         bool `json:"titleLocked"`
	SubtitleLocked      bool `json:"subtitleLocked"`
	AuthorsLocked       bool `json:"authorsLocked"`
	DescriptionLocked   bool `json:"descriptionLocked"`
	PublisherLocked     bool `json:"publisherLocked"`
	PublishedDateLocked bool `json:"publishedDateLocked"`
	SeriesLocked        bool `json:"seriesLocked"`
	ISBNLocked          bool `json:"isbnLocked"`
	PageCountLocked     bool `json:"pageCountLocked"`
	LanguageLocked      bool `json:"languageLocked"`
	CategoriesLocked    bool `json:"categoriesLocked"`
	TagsLocked          bool `json:"tagsLocked"`
	CoverLocked         bool `json:"coverLocked"`
	// AllLocked is true only when all 13 locks are true.
	AllLocked bool `json:"allLocked"`
	// FieldSources is the provenance of every lock group.
	FieldSources FieldSources `json:"fieldSources"`
	// MetadataMatchScore is 0..100, null until the first provider apply.
	MetadataMatchScore *int `json:"metadataMatchScore"`
	// ExternalIDs maps a provider id to the book's id there; {} when none.
	ExternalIDs map[string]string `json:"externalIds"`
}

// FieldSources carries all 13 lock-group keys. A value is "EMBEDDED",
// "MANUAL", "PROVIDER:<id>" or (cover only) "GENERATED"; null when the group
// is empty. A struct rather than a map so every key is always present.
type FieldSources struct {
	Title         *string `json:"title"`
	Subtitle      *string `json:"subtitle"`
	Authors       *string `json:"authors"`
	Description   *string `json:"description"`
	Publisher     *string `json:"publisher"`
	PublishedDate *string `json:"publishedDate"`
	Series        *string `json:"series"`
	ISBN          *string `json:"isbn"`
	PageCount     *string `json:"pageCount"`
	Language      *string `json:"language"`
	Categories    *string `json:"categories"`
	Tags          *string `json:"tags"`
	Cover         *string `json:"cover"`
}

// BookFile is one physical file belonging to a book.
type BookFile struct {
	ID          int64  `json:"id"`
	FileName    string `json:"fileName"`
	FileSubPath string `json:"fileSubPath"`
	FileType    string `json:"fileType"`
	SizeBytes   int64  `json:"sizeBytes"`
	Primary     bool   `json:"primary"`
	// DRMProtected is true when the scanner detected DRM encryption (US5).
	DRMProtected bool `json:"drmProtected"`
	// ArchiveEntryPath is the '/'-separated entry path inside the zip at
	// FileSubPath; null for a loose file.
	ArchiveEntryPath *string `json:"archiveEntryPath"`
}

// MediaToken is a short-lived, resource-scoped token for a media URL that
// cannot carry an Authorization header.
type MediaToken struct {
	Token     string `json:"token"`
	ExpiresIn int64  `json:"expiresIn"`
}

// Author is the author resource.
type Author struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	BookCount int64  `json:"bookCount"`
}

// Series is the series resource. It is derived from metadata rather than
// stored as its own entity, so it has no id of its own.
type Series struct {
	Name      string `json:"name"`
	BookCount int64  `json:"bookCount"`
	Total     *int32 `json:"total"`
}

// ---------------------------------------------------------------------------
// Tasks
// ---------------------------------------------------------------------------

// Task is one run of a background job.
//
// The shape is deliberately identical to the payload the WebSocket transport
// will carry later, so adding push changes the delivery mechanism and not the
// contract (api-structure.md §11.2).
type Task struct {
	ID         string       `json:"id"`
	Type       string       `json:"type"`
	Status     string       `json:"status"`
	LibraryID  *int64       `json:"libraryId"`
	Progress   TaskProgress `json:"progress"`
	StartedAt  Time         `json:"startedAt"`
	FinishedAt *Time        `json:"finishedAt"`
	Error      *string      `json:"error"`
}

// TaskProgress is the live counter a client polls.
type TaskProgress struct {
	Processed   int64  `json:"processed"`
	Total       int64  `json:"total"`
	CurrentFile string `json:"currentFile"`
}

// ---------------------------------------------------------------------------
// Settings
// ---------------------------------------------------------------------------

// PublicSettings is what the login screen needs before authenticating.
type PublicSettings struct {
	AppName        string   `json:"appName"`
	SetupCompleted bool     `json:"setupCompleted"`
	AuthMethods    []string `json:"authMethods"`
	Version        string   `json:"version"`
}

// AppSettings is the administrator's view: every mutable setting, plus the
// deployment facts an operator needs in order to read them correctly.
//
// The runtime block is read-only by construction — it reports the environment
// the process was started with (config.Config), which no request can change.
// It lives in the same resource because the questions it answers are the ones
// the settings screen provokes: why was my delete refused, where is the server
// actually looking for books.
type AppSettings struct {
	AppName         string        `json:"appName"`
	DefaultPageSize int32         `json:"defaultPageSize"`
	Jobs            JobsSettings  `json:"jobs"`
	Audit           AuditSettings `json:"audit"`
	// Metadata is always present (defaults when never written). The Google
	// Books API key is never part of it: apiKeySet only.
	Metadata MetadataSettings `json:"metadata"`
	Runtime  AppRuntime       `json:"runtime"`
}

// MetadataSettings is the metadata block of AppSettings (admin only).
type MetadataSettings struct {
	Providers          []MetadataProviderSettings `json:"providers"`
	FieldPriority      map[string][]string        `json:"fieldPriority"`
	AutoEnrichNewBooks bool                       `json:"autoEnrichNewBooks"`
	AutoApplyThreshold int32                      `json:"autoApplyThreshold"`
	DefaultReplaceMode string                     `json:"defaultReplaceMode"`
}

// MetadataProviderSettings is one provider entry. APIKeySet reports whether a
// key is stored; the key itself is write-only.
type MetadataProviderSettings struct {
	ID              string  `json:"id"`
	Enabled         bool    `json:"enabled"`
	RateLimitPerSec float64 `json:"rateLimitPerSec"`
	APIKeySet       bool    `json:"apiKeySet"`
}

// UpdateMetadataSettings is the partial metadata block of
// UpdateSettingsRequest. Unknown keys are rejected by the strict decoder.
type UpdateMetadataSettings struct {
	// Providers entries are matched by id; omitted providers are untouched.
	Providers []UpdateMetadataProvider `json:"providers"`
	// FieldPriority replaces the order of each group it names.
	FieldPriority      map[string][]string `json:"fieldPriority"`
	AutoEnrichNewBooks *bool               `json:"autoEnrichNewBooks"`
	AutoApplyThreshold *int32              `json:"autoApplyThreshold"`
	DefaultReplaceMode *string             `json:"defaultReplaceMode"`
}

// UpdateMetadataProvider is a partial provider edit. APIKey (Google Books
// only): a string sets, "" clears, absent leaves it.
type UpdateMetadataProvider struct {
	ID              string   `json:"id"`
	Enabled         *bool    `json:"enabled"`
	RateLimitPerSec *float64 `json:"rateLimitPerSec"`
	APIKey          *string  `json:"apiKey"`
}

// JobsSettings is the periodic-job block of AppSettings (admin only).
type JobsSettings struct {
	DeletedBooksCleanup DeletedBooksCleanupSettings `json:"deletedBooksCleanup"`
	LibraryRescan       LibraryRescanSettings       `json:"libraryRescan"`
}

// DeletedBooksCleanupSettings configures the soft-deleted books purge.
type DeletedBooksCleanupSettings struct {
	Enabled       bool  `json:"enabled"`
	RetentionDays int32 `json:"retentionDays"`
}

// LibraryRescanSettings configures the periodic library rescan.
type LibraryRescanSettings struct {
	Enabled       bool  `json:"enabled"`
	IntervalHours int32 `json:"intervalHours"`
}

// AuditSettings configures audit-log retention.
type AuditSettings struct {
	RetentionDays int32 `json:"retentionDays"`
}

// UpdateJobsSettings is the partial jobs block of UpdateSettingsRequest.
type UpdateJobsSettings struct {
	DeletedBooksCleanup *UpdateDeletedBooksCleanup `json:"deletedBooksCleanup"`
	LibraryRescan       *UpdateLibraryRescan       `json:"libraryRescan"`
}

// UpdateDeletedBooksCleanup is a partial deletedBooksCleanup edit.
type UpdateDeletedBooksCleanup struct {
	Enabled       *bool  `json:"enabled"`
	RetentionDays *int32 `json:"retentionDays"`
}

// UpdateLibraryRescan is a partial libraryRescan edit.
type UpdateLibraryRescan struct {
	Enabled       *bool  `json:"enabled"`
	IntervalHours *int32 `json:"intervalHours"`
}

// UpdateAuditSettings is a partial audit edit.
type UpdateAuditSettings struct {
	RetentionDays *int32 `json:"retentionDays"`
}

// AppRuntime is the environment-derived, read-only half of AppSettings.
type AppRuntime struct {
	Version string `json:"version"`
	// ReadOnlyStorage is safe mode: every file write, move, and reorganization
	// is refused with STORAGE_READ_ONLY (api-structure.md §5). Set from
	// READ_ONLY_STORAGE or DISK_TYPE=NETWORK, never from a request.
	ReadOnlyStorage bool   `json:"readOnlyStorage"`
	LibraryRoot     string `json:"libraryRoot"`
	ImportRoot      string `json:"importRoot"`
}

// UpdateSettingsRequest edits settings. Nil fields are left unchanged, so a
// client may send one key without having to read and echo the rest, and two
// administrators editing different fields do not overwrite each other.
//
// It carries no runtime block: the read-only fields are absent from the
// request shape rather than accepted and ignored, so an attempt to turn off
// safe mode over HTTP fails loudly as VALIDATION_FAILED instead of appearing
// to succeed.
type UpdateSettingsRequest struct {
	AppName         *string `json:"appName"`
	DefaultPageSize *int32  `json:"defaultPageSize"`

	Jobs  *UpdateJobsSettings  `json:"jobs"`
	Audit *UpdateAuditSettings `json:"audit"`

	Metadata *UpdateMetadataSettings `json:"metadata"`
}
