package audit

// Audit action vocabulary (data-model.md: "action is free text; the
// vocabulary lives in Go constants guarded by a call-site test"). Every
// audit(...) call site in internal/api/handler must pass one of these.
// The string values are persisted and logged: never change an existing one.
const (
	ActionLibraryScanStart      = "LIBRARY_SCAN_START"
	ActionUserCreate            = "USER_CREATE"
	ActionUserPermissionsChange = "USER_PERMISSIONS_CHANGE"
	ActionUserDelete            = "USER_DELETE"
	ActionUserPasswordChange    = "USER_PASSWORD_CHANGE"
	ActionBookDelete            = "BOOK_DELETE"
	ActionBookFileDelete        = "BOOK_FILE_DELETE"
	ActionLoginSuccess          = "LOGIN_SUCCESS"
	ActionLoginFailure          = "LOGIN_FAILURE"
	ActionLogout                = "LOGOUT"
	ActionLoginRateLimited      = "LOGIN_RATE_LIMITED"
	ActionRefreshRateLimited    = "REFRESH_RATE_LIMITED"
	ActionSetupCompleted        = "SETUP_COMPLETED"
	ActionLibraryCreate         = "LIBRARY_CREATE"
	ActionLibraryUpdate         = "LIBRARY_UPDATE"
	ActionLibraryDelete         = "LIBRARY_DELETE"
	ActionSettingsUpdate        = "SETTINGS_UPDATE"
	ActionTaskCancel            = "TASK_CANCEL"
	ActionAuditVerifyStart      = "AUDIT_VERIFY_START"
	ActionBooksPurge            = "BOOKS_PURGE"
	ActionAuditPurge            = "AUDIT_PURGE"
	ActionSessionRevoke         = "SESSION_REVOKE"
	ActionOPDSAuthFailed        = "OPDS_AUTH_FAILED"
	ActionOPDSRateLimited       = "OPDS_RATE_LIMITED"

	// M2 Metadata (DEC-077). Details carry field names, lock changes,
	// source/provenance, the cover source kind and, for a URL fetch, the host
	// only: never values, URL paths/queries or API keys.
	ActionMetadataUpdate          = "METADATA_UPDATE"
	ActionMetadataBulkEdit        = "METADATA_BULK_EDIT"
	ActionMetadataRefreshStart    = "METADATA_REFRESH_START"
	ActionMetadataProposalsApply  = "METADATA_PROPOSALS_APPLY"
	ActionMetadataProposalsReject = "METADATA_PROPOSALS_REJECT"
	ActionCoverUpdate             = "COVER_UPDATE"

	// Duplicate review (research R-12). Details carry book ids and counts only.
	ActionBookDuplicateHide         = "BOOK_DUPLICATE_HIDE"
	ActionBookDuplicateUnhide       = "BOOK_DUPLICATE_UNHIDE"
	ActionBookDuplicateKeeperChange = "BOOK_DUPLICATE_KEEPER_CHANGE"
	ActionBookDuplicateDismiss      = "BOOK_DUPLICATE_DISMISS"
)

// Actions returns every registered action string, in declaration order.
// Keep in sync with the const block above (TestAuditActionsRegistryComplete
// enforces it).
func Actions() []string {
	return []string{
		ActionLibraryScanStart,
		ActionUserCreate,
		ActionUserPermissionsChange,
		ActionUserDelete,
		ActionUserPasswordChange,
		ActionBookDelete,
		ActionBookFileDelete,
		ActionLoginSuccess,
		ActionLoginFailure,
		ActionLogout,
		ActionLoginRateLimited,
		ActionRefreshRateLimited,
		ActionSetupCompleted,
		ActionLibraryCreate,
		ActionLibraryUpdate,
		ActionLibraryDelete,
		ActionSettingsUpdate,
		ActionTaskCancel,
		ActionAuditVerifyStart,
		ActionBooksPurge,
		ActionAuditPurge,
		ActionSessionRevoke,
		ActionOPDSAuthFailed,
		ActionOPDSRateLimited,
		ActionMetadataUpdate,
		ActionMetadataBulkEdit,
		ActionMetadataRefreshStart,
		ActionMetadataProposalsApply,
		ActionMetadataProposalsReject,
		ActionCoverUpdate,
		ActionBookDuplicateHide,
		ActionBookDuplicateUnhide,
		ActionBookDuplicateKeeperChange,
		ActionBookDuplicateDismiss,
	}
}

// KeeperLostDetails is the details payload of the system
// ActionBookDuplicateKeeperChange row written when a lost keeper hands over to
// its best hidden copy (FR-028, R-12). Every caller that receives a promotion
// from the store audits it with this shape.
func KeeperLostDetails(oldKeeper, newKeeper int64, repointed []int64) map[string]any {
	if repointed == nil {
		repointed = []int64{}
	}
	return map[string]any{
		"reason":      "KEEPER_LOST",
		"oldKeeperId": oldKeeper,
		"newKeeperId": newKeeper,
		"repointed":   repointed,
	}
}
