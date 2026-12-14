package domain

// Settings is the mutable application configuration that lives in the
// database.
//
// The split against config.Config is deliberate and worth stating, because
// every later milestone will be tempted to blur it. Environment variables
// configure the *deployment* — where content lives, how to reach the database,
// what address to bind, whether storage is safe to write. An operator sets
// them once in a compose file and restarts to change them. Settings configure
// the *product*, and an administrator changes them at runtime through the API
// with no restart. Nothing here can move a content root, open a port, or
// disarm a safety property; those stay in the environment where a running
// server cannot rewrite them.
//
// Persisted as key-value rows in app_settings (reverse-engineering.md §7:
// AppSettingEntity keyed by AppSettingKey) rather than as one wide row, so a
// later milestone adds a key without a migration, and an unknown key left
// behind by a downgrade is ignored rather than fatal.
type Settings struct {
	// AppName titles the browser tab and the sign-in screen. Part of the
	// public subset: the login screen needs it before anyone has
	// authenticated (api-structure.md §7.6).
	AppName string

	// DefaultPageSize is the page size a list endpoint uses when the client
	// names none. A 50,000-book library and a 500-book library want different
	// defaults, which is why this is an administrator's choice rather than a
	// constant (reverse-engineering.md §17: density as a first-class setting).
	DefaultPageSize int32

	// Jobs configures the periodic background jobs. Administrator-only.
	Jobs JobSettings

	// Audit configures audit-log retention. Administrator-only.
	Audit AuditSettings

	// Metadata configures metadata providers and enrichment (FR-034).
	// Administrator-only; every key is non-public.
	Metadata MetadataSettings
}

// JobSettings groups the periodic-job switches (FR-J-09/10/11).
type JobSettings struct {
	DeletedBooksCleanup DeletedBooksCleanupSettings
	LibraryRescan       LibraryRescanSettings
}

// DeletedBooksCleanupSettings controls the purge of soft-deleted books.
type DeletedBooksCleanupSettings struct {
	Enabled       bool
	RetentionDays int32
}

// LibraryRescanSettings controls the periodic library rescan.
type LibraryRescanSettings struct {
	Enabled       bool
	IntervalHours int32
}

// AuditSettings controls how long audit-log rows are kept.
type AuditSettings struct {
	RetentionDays int32
}

// Setting keys as stored in app_settings.key. The wire names in the DTO are
// camelCase; these are the storage names, and the two are mapped explicitly so
// renaming one never silently renames the other.
const (
	SettingAppName         = "app.name"
	SettingDefaultPageSize = "books.defaultPageSize"

	SettingDeletedBooksCleanupEnabled       = "jobs.deletedBooksCleanup.enabled"
	SettingDeletedBooksCleanupRetentionDays = "jobs.deletedBooksCleanup.retentionDays"
	SettingLibraryRescanEnabled             = "jobs.libraryRescan.enabled"
	SettingLibraryRescanIntervalHours       = "jobs.libraryRescan.intervalHours"
	SettingAuditRetentionDays               = "audit.retentionDays"
)

// DefaultAppName and DefaultPageSize are what a fresh install runs with, and
// the fallback for any key absent from the database — so a settings row that
// was never written, or a key added by a newer version and rolled back, still
// yields a working server rather than an empty title and a zero-sized page.
const (
	DefaultAppName  = "BookShop"
	DefaultPageSize = int32(20)
)

// Defaults and minimums for the job and audit settings (architecture §3.3,
// A23). Both periodic jobs are disabled out of the box.
const (
	DefaultDeletedBooksRetentionDays = int32(30)
	DefaultLibraryRescanIntervalHrs  = int32(24)
	DefaultAuditRetentionDays        = int32(365)

	MinDeletedBooksRetentionDays = int32(1)
	MinLibraryRescanIntervalHrs  = int32(1)
	MinAuditRetentionDays        = int32(7)
)

// DefaultSettings returns the built-in defaults.
func DefaultSettings() Settings {
	return Settings{
		AppName:         DefaultAppName,
		DefaultPageSize: DefaultPageSize,
		Jobs: JobSettings{
			DeletedBooksCleanup: DeletedBooksCleanupSettings{RetentionDays: DefaultDeletedBooksRetentionDays},
			LibraryRescan:       LibraryRescanSettings{IntervalHours: DefaultLibraryRescanIntervalHrs},
		},
		Audit:    AuditSettings{RetentionDays: DefaultAuditRetentionDays},
		Metadata: DefaultMetadataSettings(),
	}
}

// PublicKeys are the setting keys readable without authentication. Storage
// marks each row public as well; this list is what decides the flag on write,
// so a key is never accidentally published by an UPDATE that forgot it.
var PublicKeys = map[string]bool{
	SettingAppName: true,
}
