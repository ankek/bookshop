package dto

// AuditLog is one row of the audit trail as served by GET /audit-logs.
// The row hash is internal to the chain and is never exposed.
type AuditLog struct {
	ID            int64          `json:"id"`
	OccurredAt    Time           `json:"occurredAt"`
	Action        string         `json:"action"`
	Actor         string         `json:"actor"`
	RemoteAddress string         `json:"remoteAddress"`
	Details       map[string]any `json:"details"`
}
