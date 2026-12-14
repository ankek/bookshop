package dto

// M2 metadata wire types (contracts/metadata-rest.md, covers.md,
// refresh-proposals.md, settings-providers.md). Introduced by the router
// skeleton (T010) so the story tasks fill in behaviour, not names; each story
// task may refine the types it owns. Every type is registered in
// tags_test.go's allWireTypes.

// UpdateMetadataRequest is the body of PUT /books/{id}/metadata: a flat
// partial update. A value key that is absent leaves the field unchanged and
// null clears it (title is not nullable). Lock keys are <group>Locked. The
// handler decodes with DisallowUnknownFields, so read-only keys
// (fieldSources, allLocked, metadataMatchScore, externalIds, coverUpdatedAt)
// and unknown keys are 400 VALIDATION_FAILED.
type UpdateMetadataRequest struct {
	Title         Optional[string]   `json:"title"`
	Subtitle      Optional[string]   `json:"subtitle"`
	Authors       Optional[[]string] `json:"authors"`
	Description   Optional[string]   `json:"description"`
	Publisher     Optional[string]   `json:"publisher"`
	PublishedDate Optional[string]   `json:"publishedDate"`
	SeriesName    Optional[string]   `json:"seriesName"`
	SeriesNumber  Optional[float64]  `json:"seriesNumber"`
	SeriesTotal   Optional[int32]    `json:"seriesTotal"`
	ISBN10        Optional[string]   `json:"isbn10"`
	ISBN13        Optional[string]   `json:"isbn13"`
	PageCount     Optional[int32]    `json:"pageCount"`
	Language      Optional[string]   `json:"language"`
	Categories    Optional[[]string] `json:"categories"`
	Tags          Optional[[]string] `json:"tags"`

	TitleLocked         Optional[bool] `json:"titleLocked"`
	SubtitleLocked      Optional[bool] `json:"subtitleLocked"`
	AuthorsLocked       Optional[bool] `json:"authorsLocked"`
	DescriptionLocked   Optional[bool] `json:"descriptionLocked"`
	PublisherLocked     Optional[bool] `json:"publisherLocked"`
	PublishedDateLocked Optional[bool] `json:"publishedDateLocked"`
	SeriesLocked        Optional[bool] `json:"seriesLocked"`
	ISBNLocked          Optional[bool] `json:"isbnLocked"`
	PageCountLocked     Optional[bool] `json:"pageCountLocked"`
	LanguageLocked      Optional[bool] `json:"languageLocked"`
	CategoriesLocked    Optional[bool] `json:"categoriesLocked"`
	TagsLocked          Optional[bool] `json:"tagsLocked"`
	CoverLocked         Optional[bool] `json:"coverLocked"`

	// Source marks the values as a provider candidate apply: PROVIDER:<id>
	// provenance, no auto-lock, score recomputed server-side.
	Source *MetadataSource `json:"source"`
}

// MetadataSource names a provider record: PUT …/metadata `source` and
// cover/fetch `{provider, externalId}`.
type MetadataSource struct {
	Provider   string `json:"provider"`
	ExternalID string `json:"externalId"`
}

// CandidatesRequest is the optional override body of
// POST /books/{id}/metadata/candidates.
type CandidatesRequest struct {
	ISBN      *string  `json:"isbn"`
	Title     *string  `json:"title"`
	Author    *string  `json:"author"`
	Providers []string `json:"providers"`
}

// CandidatesResponse is the candidates result (architecture §7.2).
type CandidatesResponse struct {
	BookID     int64                     `json:"bookId"`
	Query      CandidateQuery            `json:"query"`
	Providers  []CandidateProviderStatus `json:"providers"`
	Candidates []Candidate               `json:"candidates"`
}

// CandidateQuery is the query the candidates search actually ran.
type CandidateQuery struct {
	ISBN    *string  `json:"isbn"`
	Title   *string  `json:"title"`
	Authors []string `json:"authors"`
}

// CandidateProviderStatus is one provider's outcome: status is
// OK|NO_RESULTS|UNAVAILABLE|DISABLED; error never carries a key or URL query.
type CandidateProviderStatus struct {
	ID     string  `json:"id"`
	Status string  `json:"status"`
	Error  *string `json:"error"`
}

// Candidate is one provider record scored against the book.
type Candidate struct {
	Provider   string            `json:"provider"`
	ExternalID string            `json:"externalId"`
	MatchScore int               `json:"matchScore"`
	Metadata   CandidateMetadata `json:"metadata"`
	CoverURL   *string           `json:"coverUrl"`
}

// CandidateMetadata is a provider record's values, keyed like BookMetadata.
type CandidateMetadata struct {
	Title         *string  `json:"title"`
	Subtitle      *string  `json:"subtitle"`
	Authors       []string `json:"authors"`
	Description   *string  `json:"description"`
	Publisher     *string  `json:"publisher"`
	PublishedDate *Time    `json:"publishedDate"`
	SeriesName    *string  `json:"seriesName"`
	SeriesNumber  *float64 `json:"seriesNumber"`
	SeriesTotal   *int32   `json:"seriesTotal"`
	ISBN10        *string  `json:"isbn10"`
	ISBN13        *string  `json:"isbn13"`
	PageCount     *int32   `json:"pageCount"`
	Language      *string  `json:"language"`
	Categories    []string `json:"categories"`
}

// BulkEditRequest is the body of POST /books/metadata/bulk-edit. Every block
// is optional, but at least one must be non-empty; more than 500 ids is
// 400 BULK_LIMIT_EXCEEDED.
type BulkEditRequest struct {
	BookIDs []int64         `json:"bookIds"`
	Set     *BulkEditValues `json:"set"`
	Add     *BulkEditLists  `json:"add"`
	Remove  *BulkEditLists  `json:"remove"`
	Locks   *BulkEditLocks  `json:"locks"`
}

// BulkEditValues are the value keys a bulk edit sets on every book (absent
// leaves the field unchanged, null clears it).
type BulkEditValues struct {
	Title         Optional[string]   `json:"title"`
	Subtitle      Optional[string]   `json:"subtitle"`
	Authors       Optional[[]string] `json:"authors"`
	Description   Optional[string]   `json:"description"`
	Publisher     Optional[string]   `json:"publisher"`
	PublishedDate Optional[string]   `json:"publishedDate"`
	SeriesName    Optional[string]   `json:"seriesName"`
	SeriesNumber  Optional[float64]  `json:"seriesNumber"`
	SeriesTotal   Optional[int32]    `json:"seriesTotal"`
	ISBN10        Optional[string]   `json:"isbn10"`
	ISBN13        Optional[string]   `json:"isbn13"`
	PageCount     Optional[int32]    `json:"pageCount"`
	Language      Optional[string]   `json:"language"`
	Categories    Optional[[]string] `json:"categories"`
	Tags          Optional[[]string] `json:"tags"`
}

// BulkEditLists are the multi-valued groups a bulk edit adds to or removes
// from (case-insensitive trim match; add of existing / remove of absent is a
// no-op).
type BulkEditLists struct {
	Authors    []string `json:"authors"`
	Categories []string `json:"categories"`
	Tags       []string `json:"tags"`
}

// BulkEditLocks are the <group>Locked toggles of a bulk edit; nil leaves the
// lock unchanged.
type BulkEditLocks struct {
	TitleLocked         *bool `json:"titleLocked"`
	SubtitleLocked      *bool `json:"subtitleLocked"`
	AuthorsLocked       *bool `json:"authorsLocked"`
	DescriptionLocked   *bool `json:"descriptionLocked"`
	PublisherLocked     *bool `json:"publisherLocked"`
	PublishedDateLocked *bool `json:"publishedDateLocked"`
	SeriesLocked        *bool `json:"seriesLocked"`
	ISBNLocked          *bool `json:"isbnLocked"`
	PageCountLocked     *bool `json:"pageCountLocked"`
	LanguageLocked      *bool `json:"languageLocked"`
	CategoriesLocked    *bool `json:"categoriesLocked"`
	TagsLocked          *bool `json:"tagsLocked"`
	CoverLocked         *bool `json:"coverLocked"`
}

// BulkEditResponse is the bulk edit result.
type BulkEditResponse struct {
	Updated int `json:"updated"`
}

// CoverFetchRequest is the body of POST /books/{id}/cover/fetch: exactly one
// of url or {provider, externalId}.
type CoverFetchRequest struct {
	URL        *string `json:"url"`
	Provider   *string `json:"provider"`
	ExternalID *string `json:"externalId"`
}

// CoverUpdated is the response of every cover route.
type CoverUpdated struct {
	BookID         int64 `json:"bookId"`
	CoverUpdatedAt Time  `json:"coverUpdatedAt"`
}

// MetadataRefreshRequest is the body of POST /metadata/refresh: exactly one of
// bookIds / libraryId. Response 202 is the existing Task resource.
type MetadataRefreshRequest struct {
	BookIDs               []int64             `json:"bookIds"`
	LibraryID             *int64              `json:"libraryId"`
	Mode                  string              `json:"mode"`
	Review                *bool               `json:"review"`
	FieldPriority         map[string][]string `json:"fieldPriority"`
	GenerateMissingCovers *bool               `json:"generateMissingCovers"`
}

// MetadataRefreshSummary is GET /metadata/refresh/{taskId}/summary. Outcomes always
// carries all eight keys (PENDING, APPLIED, PROPOSED, UNCHANGED,
// SKIPPED_LOCKED, NO_MATCH, PROVIDER_UNAVAILABLE, FAILED); a map because the
// keys are upper-case enum values, not camelCase field names.
type MetadataRefreshSummary struct {
	TaskID   string         `json:"taskId"`
	Total    int            `json:"total"`
	Outcomes map[string]int `json:"outcomes"`
}

// Proposal is a pending metadata proposal (architecture §7.3). TaskID is null
// when the run's task was deleted.
type Proposal struct {
	ID         int64           `json:"id"`
	BookID     int64           `json:"bookId"`
	Title      string          `json:"title"`
	TaskID     *string         `json:"taskId"`
	Provider   string          `json:"provider"`
	ExternalID string          `json:"externalId"`
	MatchScore int             `json:"matchScore"`
	CreatedAt  Time            `json:"createdAt"`
	ExpiresAt  Time            `json:"expiresAt"`
	Fields     []ProposalField `json:"fields"`
	CoverURL   *string         `json:"coverUrl"`
}

// ProposalField is one proposed change. Current and Proposed carry the
// group's own JSON type (string, number, list or series object).
type ProposalField struct {
	Field         string  `json:"field"`
	Current       any     `json:"current"`
	Proposed      any     `json:"proposed"`
	CurrentSource *string `json:"currentSource"`
}

// ApplyProposalsRequest is POST /metadata/proposals/apply: either items, or
// all with minScore (and optionally libraryId).
type ApplyProposalsRequest struct {
	Items     []ApplyProposalItem `json:"items"`
	All       bool                `json:"all"`
	MinScore  *int                `json:"minScore"`
	LibraryID *int64              `json:"libraryId"`
}

// ApplyProposalItem selects one proposal; nil Fields applies every field.
type ApplyProposalItem struct {
	ID     int64    `json:"id"`
	Fields []string `json:"fields"`
}

// ApplyProposalsResponse reports per-proposal results and how many matching
// proposals remain for an {all:true} call.
type ApplyProposalsResponse struct {
	Results   []ApplyProposalResult `json:"results"`
	Remaining int                   `json:"remaining"`
}

// ApplyProposalResult is one proposal's apply outcome.
type ApplyProposalResult struct {
	ID      int64          `json:"id"`
	BookID  int64          `json:"bookId"`
	Applied []string       `json:"applied"`
	Skipped []SkippedField `json:"skipped"`
}

// SkippedField is a field not applied; reason is
// LOCKED|CHANGED|EXPIRED|NOT_SELECTED.
type SkippedField struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// RejectProposalsRequest is POST /metadata/proposals/reject: either ids, or
// all with optional maxScore / libraryId.
type RejectProposalsRequest struct {
	IDs       []int64 `json:"ids"`
	All       bool    `json:"all"`
	MaxScore  *int    `json:"maxScore"`
	LibraryID *int64  `json:"libraryId"`
}

// RejectProposalsResponse is the reject result.
type RejectProposalsResponse struct {
	Rejected int `json:"rejected"`
}

// ProviderStatusList is GET /metadata/providers.
type ProviderStatusList struct {
	Providers []ProviderStatus `json:"providers"`
}

// ProviderStatus is one provider's health: circuit is CLOSED|OPEN; counts
// cover an in-memory 24 h window reset on restart.
type ProviderStatus struct {
	ID            string  `json:"id"`
	Enabled       bool    `json:"enabled"`
	Circuit       string  `json:"circuit"`
	LastSuccessAt *Time   `json:"lastSuccessAt"`
	LastErrorAt   *Time   `json:"lastErrorAt"`
	LastError     *string `json:"lastError"`
	Requests24h   int     `json:"requests24h"`
	Failures24h   int     `json:"failures24h"`
}
