// Package domain holds the core types shared by the store, service, and API
// layers.
package domain

// Permission is one fine-grained capability.
//
// The model is individual capabilities, not roles (input.md §3: "~25 distinct
// capabilities including a separate one per bulk operation"). The Java enum
// carries 27. Every live one is listed here even when its feature is deferred,
// so the user DTO's wire shape is correct from the start and adding a feature
// later does not change the contract. Retired capabilities are not: see
// LegacyPermission.
type Permission string

const (
	PermUpload         Permission = "CAN_UPLOAD"
	PermDownload       Permission = "CAN_DOWNLOAD"
	PermEditMetadata   Permission = "CAN_EDIT_METADATA"
	PermManageLibrary  Permission = "CAN_MANAGE_LIBRARY"
	PermDeleteBook     Permission = "CAN_DELETE_BOOK"
	PermEmailBook      Permission = "CAN_EMAIL_BOOK"
	PermAccessBookdrop Permission = "CAN_ACCESS_BOOKDROP"
	PermSyncKobo       Permission = "CAN_SYNC_KOBO"
	PermSyncKOReader   Permission = "CAN_SYNC_KOREADER"
	PermViewStats      Permission = "CAN_VIEW_STATS"
	PermManageTasks    Permission = "CAN_MANAGE_TASKS"
	PermManageFonts    Permission = "CAN_MANAGE_FONTS"
	PermManageIcons    Permission = "CAN_MANAGE_ICONS"

	PermBulkEdit            Permission = "CAN_BULK_EDIT"
	PermBulkDelete          Permission = "CAN_BULK_DELETE"
	PermBulkMetadataRefresh Permission = "CAN_BULK_METADATA_REFRESH"
	PermBulkEmail           Permission = "CAN_BULK_EMAIL"
	PermBulkShelfAssign     Permission = "CAN_BULK_SHELF_ASSIGN"
	PermBulkMoveFiles       Permission = "CAN_BULK_MOVE_FILES"
)

// AllPermissions is the ordered set. Order is stable so the settings screen
// renders consistently.
var AllPermissions = []Permission{
	PermUpload, PermDownload, PermEditMetadata, PermManageLibrary, PermDeleteBook,
	PermEmailBook, PermAccessBookdrop, PermSyncKobo, PermSyncKOReader,
	PermViewStats, PermManageTasks, PermManageFonts, PermManageIcons,
	PermBulkEdit, PermBulkDelete, PermBulkMetadataRefresh, PermBulkEmail,
	PermBulkShelfAssign, PermBulkMoveFiles,
}

var permissionSet = func() map[Permission]struct{} {
	m := make(map[Permission]struct{}, len(AllPermissions))
	for _, p := range AllPermissions {
		m[p] = struct{}{}
	}
	return m
}()

// legacyPermissions are capabilities this build no longer grants or checks.
// A stored row or a client that still sends one is tolerated: it is dropped
// rather than rejected, and it never appears on the wire.
//
// CAN_ACCESS_OPDS: every registered user may use the OPDS catalog with their
// own login (spec 007 FR-3), so the capability is gone.
var legacyPermissions = map[Permission]struct{}{
	"CAN_ACCESS_OPDS": {},
}

// LegacyPermission reports whether p is a retired capability that callers
// must silently ignore.
func LegacyPermission(p Permission) bool {
	_, ok := legacyPermissions[p]
	return ok
}

// ValidPermission reports whether p is a known capability.
func ValidPermission(p Permission) bool {
	_, ok := permissionSet[p]
	return ok
}

// Permissions is a user's granted capability set.
type Permissions map[Permission]bool

// Has reports whether the capability is granted.
//
// An administrator implicitly holds every capability: the admin flag is a
// separate axis from the capability set, matching the Java model where
// permissions are granted individually but an admin is not restricted by them.
func (p Permissions) Has(perm Permission) bool { return p[perm] }

// Complete returns the set with every known permission present, so the wire
// shape always carries every key. Absent means false, but the key must exist —
// the Angular settings screen binds checkboxes to them.
func (p Permissions) Complete() Permissions {
	out := make(Permissions, len(AllPermissions))
	for _, perm := range AllPermissions {
		out[perm] = p[perm]
	}
	return out
}
