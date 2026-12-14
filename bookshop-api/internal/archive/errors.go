package archive

// ErrorCode classifies why an archive could not be indexed.
type ErrorCode string

// Codes carried by *UnreadableError.
const (
	CodeCorrupt        ErrorCode = "CORRUPT"
	CodeTooManyEntries ErrorCode = "TOO_MANY_ENTRIES"
	CodeTimeout        ErrorCode = "TIMEOUT"
	CodeIOError        ErrorCode = "IO_ERROR"
)

// UnreadableError is the only error type ReadIndex returns.
type UnreadableError struct {
	Code ErrorCode
	Err  error
}

func (e *UnreadableError) Error() string {
	if e.Err != nil {
		return "archive unreadable: " + string(e.Code) + ": " + e.Err.Error()
	}
	return "archive unreadable: " + string(e.Code)
}

func (e *UnreadableError) Unwrap() error { return e.Err }

// Reason is why an entry was skipped (counted in Index.Skipped).
type Reason string

// Skip reasons, in filter order.
const (
	ReasonUnsafeName       Reason = "UNSAFE_NAME"
	ReasonSymlink          Reason = "SYMLINK"
	ReasonUnsupportedMeth  Reason = "UNSUPPORTED_METHOD"
	ReasonNestedArchive    Reason = "NESTED_ARCHIVE"
	ReasonCompressionRatio Reason = "COMPRESSION_RATIO"
	ReasonDuplicateName    Reason = "DUPLICATE_NAME"
)
