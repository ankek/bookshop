package dto

// SetReadStatusRequest is the body of PUT /books/{id}/read-status.
type SetReadStatusRequest struct {
	// Status is exactly UNREAD, READING or READ (case-sensitive).
	Status string `json:"status"`
}

// ReadStatus is the setter's response: the caller's own status for one book.
type ReadStatus struct {
	BookID    int64  `json:"bookId"`
	Status    string `json:"status"`
	UpdatedAt Time   `json:"updatedAt"`
}
