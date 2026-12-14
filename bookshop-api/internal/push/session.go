package push

// Reasons carried by `/queue/session-revoked` (contracts/ws-push.md). They are
// part of the wire contract; clients show them on the login page.
const (
	ReasonUserDeleted   = "USER_DELETED"
	ReasonPasswordReset = "PASSWORD_RESET"
)

// SessionNotifier is what account-management handlers need from the hub: end
// a user's sockets, and drop their cached authorization after a permission
// or library-assignment change (A3). *Hub satisfies it. Handlers treat a nil
// SessionNotifier as "no push configured".
type SessionNotifier interface {
	// Revoke sends `/queue/session-revoked` with reason to every socket of the
	// user and closes them (4401). Call it only after the change committed.
	Revoke(userID int64, reason string) error
	// Invalidate drops the user's cached authorization.
	Invalidate(userID int64)
}

var _ SessionNotifier = (*Hub)(nil)
