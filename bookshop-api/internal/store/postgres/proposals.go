package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
)

// ProposalRow is a proposal with the book columns the API shows next to it.
type ProposalRow struct {
	domain.Proposal
	LibraryID int64
	Title     string
}

// ProposalFilter narrows ListProposals. Nil fields do not filter.
type ProposalFilter struct {
	LibraryID *int64
	TaskID    *string
	MinScore  *int
	MaxScore  *int
}

// Proposal sort fields (the whitelist of the list route).
const (
	ProposalSortScore   = "matchScore"
	ProposalSortCreated = "createdAt"
	ProposalSortTitle   = "title"
)

// ProposalStore is metadata_proposals: at most one pending row per book.
type ProposalStore struct{ pool *pgxpool.Pool }

// NewProposalStore wraps the pool.
func NewProposalStore(pool *pgxpool.Pool) *ProposalStore { return &ProposalStore{pool: pool} }

// storedField is one entry of the metadata_proposals.fields jsonb object.
type storedField struct {
	Current    json.RawMessage `json:"current"`
	Proposed   json.RawMessage `json:"proposed"`
	BaseSource string          `json:"baseSource"`
	BaseHash   string          `json:"baseHash"`
}

func marshalProposalFields(fields []domain.ProposalField) ([]byte, error) {
	m := make(map[string]storedField, len(fields))
	for _, f := range fields {
		sf := storedField{Current: f.Current, Proposed: f.Proposed, BaseSource: f.CurrentSource, BaseHash: f.BaseHash}
		if len(sf.Current) == 0 {
			sf.Current = json.RawMessage("null")
		}
		if len(sf.Proposed) == 0 {
			sf.Proposed = json.RawMessage("null")
		}
		m[f.Field] = sf
	}
	return json.Marshal(m)
}

// unmarshalProposalFields returns the fields in wire (registry) order.
func unmarshalProposalFields(raw []byte) ([]domain.ProposalField, error) {
	m := map[string]storedField{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode proposal fields: %w", err)
	}
	out := make([]domain.ProposalField, 0, len(m))
	emit := func(k string) {
		sf := m[k]
		out = append(out, domain.ProposalField{
			Field: k, Current: sf.Current, Proposed: sf.Proposed, CurrentSource: sf.BaseSource, BaseHash: sf.BaseHash,
		})
		delete(m, k)
	}
	for _, g := range metadata.Groups() {
		if _, ok := m[string(g)]; ok {
			emit(string(g))
		}
	}
	rest := make([]string, 0, len(m))
	for k := range m {
		rest = append(rest, k)
	}
	slices.Sort(rest)
	for _, k := range rest {
		emit(k)
	}
	return out, nil
}

// UpsertProposalTx stores p as the book's only pending proposal, replacing any
// existing one (supersede), and returns the row id. p.ExpiresAt must be set by
// the caller; p.ID and p.CreatedAt are ignored.
func (s *ProposalStore) UpsertProposalTx(ctx context.Context, tx pgx.Tx, p domain.Proposal) (int64, error) {
	fields, err := marshalProposalFields(p.Fields)
	if err != nil {
		return 0, fmt.Errorf("encode proposal fields: %w", err)
	}
	// Supersede = delete + insert, so the replaced proposal's id stops
	// resolving instead of silently becoming the new one.
	if _, err := tx.Exec(ctx, `DELETE FROM metadata_proposals WHERE book_id = $1`, p.BookID); err != nil {
		return 0, fmt.Errorf("supersede proposal: %w", err)
	}
	var id int64
	err = tx.QueryRow(ctx,
		`INSERT INTO metadata_proposals (book_id, task_id, provider, external_id, match_score, fields, cover_url, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
		p.BookID, p.TaskID, p.Provider, p.ExternalID, p.MatchScore, fields, p.CoverURL, p.ExpiresAt).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("insert proposal: %w", err)
	}
	return id, nil
}

const proposalSelect = `SELECT p.id, p.book_id, p.task_id, p.provider, p.external_id, p.match_score, p.fields,
	       p.cover_url, p.created_at, p.expires_at, b.library_id, COALESCE(m.title, '')
	  FROM metadata_proposals p
	  JOIN books b ON b.id = p.book_id
	  LEFT JOIN book_metadata m ON m.book_id = p.book_id`

func scanProposalRow(rows pgx.Rows) (ProposalRow, error) {
	var (
		r   ProposalRow
		raw []byte
	)
	if err := rows.Scan(&r.ID, &r.BookID, &r.TaskID, &r.Provider, &r.ExternalID, &r.MatchScore, &raw,
		&r.CoverURL, &r.CreatedAt, &r.ExpiresAt, &r.LibraryID, &r.Title); err != nil {
		return r, fmt.Errorf("scan proposal: %w", err)
	}
	var err error
	if r.Fields, err = unmarshalProposalFields(raw); err != nil {
		return r, err
	}
	return r, nil
}

func collectProposalRows(rows pgx.Rows) ([]ProposalRow, error) {
	defer rows.Close()
	out := []ProposalRow{}
	for rows.Next() {
		r, err := scanProposalRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// proposalVisible adds the visibility predicates: the book is not deleted and,
// for a non-admin user, in a granted library. A nil user is the system actor.
func proposalVisible(qb *queryBuilder, user *domain.User) {
	qb.where(ActiveBookPred)
	if user != nil && !user.Admin {
		qb.where("b.library_id = ANY(" + qb.arg(user.LibraryIDs) + ")")
	}
}

// ProposalByID reads one proposal visible to user and not expired at now;
// anything else (unknown, invisible, expired) is ErrNotFound. A nil user is the
// system actor.
func (s *ProposalStore) ProposalByID(ctx context.Context, q Queryer, user *domain.User, id int64, now time.Time) (*ProposalRow, error) {
	qb := newQueryBuilder()
	proposalVisible(qb, user)
	qb.where("p.id = " + qb.arg(id))
	qb.where("p.expires_at > " + qb.arg(now))
	rows, err := q.Query(ctx, proposalSelect+qb.whereClause(), qb.args()...)
	if err != nil {
		return nil, fmt.Errorf("proposal by id: %w", err)
	}
	got, err := collectProposalRows(rows)
	if err != nil {
		return nil, err
	}
	if len(got) == 0 {
		return nil, ErrNotFound
	}
	return &got[0], nil
}

// ListProposals returns one page of the proposals visible to user that have not
// expired at now, plus the total of the filtered set. field is one of the
// ProposalSort* constants. Ties break on id so paging is stable.
func (s *ProposalStore) ListProposals(ctx context.Context, q Queryer, user *domain.User, f ProposalFilter,
	field string, desc bool, now time.Time, limit, offset int) ([]ProposalRow, int64, error) {
	order, ok := map[string]string{
		ProposalSortScore:   "p.match_score",
		ProposalSortCreated: "p.created_at",
		ProposalSortTitle:   "lower(COALESCE(m.title, ''))",
	}[field]
	if !ok {
		return nil, 0, fmt.Errorf("list proposals: unknown sort field %q", field)
	}
	dir := "ASC"
	if desc {
		dir = "DESC"
	}

	qb := newQueryBuilder()
	proposalVisible(qb, user)
	qb.where("p.expires_at > " + qb.arg(now))
	if f.LibraryID != nil {
		qb.where("b.library_id = " + qb.arg(*f.LibraryID))
	}
	if f.TaskID != nil {
		qb.where("p.task_id = " + qb.arg(*f.TaskID))
	}
	if f.MinScore != nil {
		qb.where("p.match_score >= " + qb.arg(*f.MinScore))
	}
	if f.MaxScore != nil {
		qb.where("p.match_score <= " + qb.arg(*f.MaxScore))
	}
	where := qb.whereClause()

	countRows, err := q.Query(ctx,
		`SELECT count(*) FROM metadata_proposals p JOIN books b ON b.id = p.book_id
		  LEFT JOIN book_metadata m ON m.book_id = p.book_id`+where, qb.args()...)
	if err != nil {
		return nil, 0, fmt.Errorf("count proposals: %w", err)
	}
	var total int64
	for countRows.Next() {
		if err := countRows.Scan(&total); err != nil {
			countRows.Close()
			return nil, 0, fmt.Errorf("count proposals: %w", err)
		}
	}
	countRows.Close()
	if err := countRows.Err(); err != nil {
		return nil, 0, fmt.Errorf("count proposals: %w", err)
	}

	args := append(qb.args(), limit, offset)
	n := len(args)
	rows, err := q.Query(ctx,
		fmt.Sprintf(`%s%s ORDER BY %s %s, p.id %s LIMIT $%d OFFSET $%d`, proposalSelect, where, order, dir, dir, n-1, n), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list proposals: %w", err)
	}
	out, err := collectProposalRows(rows)
	return out, total, err
}

// ProposalIDs returns the ids of the visible, unexpired proposals matching f.
func (s *ProposalStore) ProposalIDs(ctx context.Context, q Queryer, user *domain.User, f ProposalFilter, now time.Time) ([]int64, error) {
	qb := newQueryBuilder()
	proposalVisible(qb, user)
	qb.where("p.expires_at > " + qb.arg(now))
	if f.LibraryID != nil {
		qb.where("b.library_id = " + qb.arg(*f.LibraryID))
	}
	if f.TaskID != nil {
		qb.where("p.task_id = " + qb.arg(*f.TaskID))
	}
	if f.MinScore != nil {
		qb.where("p.match_score >= " + qb.arg(*f.MinScore))
	}
	if f.MaxScore != nil {
		qb.where("p.match_score <= " + qb.arg(*f.MaxScore))
	}
	rows, err := q.Query(ctx, `SELECT p.id FROM metadata_proposals p JOIN books b ON b.id = p.book_id`+
		qb.whereClause()+` ORDER BY p.id`, qb.args()...)
	if err != nil {
		return nil, fmt.Errorf("proposal ids: %w", err)
	}
	defer rows.Close()
	out := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("proposal ids: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ProposalsByIDsTx locks (FOR UPDATE) and returns the visible proposals among
// ids, EXPIRED ONES INCLUDED (apply reports them per field). Unknown or
// invisible ids are simply absent from the result.
func (s *ProposalStore) ProposalsByIDsTx(ctx context.Context, tx pgx.Tx, user *domain.User, ids []int64) ([]ProposalRow, error) {
	if len(ids) == 0 {
		return []ProposalRow{}, nil
	}
	qb := newQueryBuilder()
	proposalVisible(qb, user)
	qb.where("p.id = ANY(" + qb.arg(ids) + ")")
	rows, err := tx.Query(ctx, proposalSelect+qb.whereClause()+" ORDER BY p.id FOR UPDATE OF p", qb.args()...)
	if err != nil {
		return nil, fmt.Errorf("proposals by ids: %w", err)
	}
	return collectProposalRows(rows)
}

// DeleteProposalsTx removes proposals by id and returns how many were deleted.
func (s *ProposalStore) DeleteProposalsTx(ctx context.Context, tx pgx.Tx, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `DELETE FROM metadata_proposals WHERE id = ANY($1)`, ids)
	if err != nil {
		return 0, fmt.Errorf("delete proposals: %w", err)
	}
	return tag.RowsAffected(), nil
}

// PurgeExpiredProposals deletes every proposal expired at now and returns how
// many (run once at the start of each refresh).
func (s *ProposalStore) PurgeExpiredProposals(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM metadata_proposals WHERE expires_at <= $1`, now)
	if err != nil {
		return 0, fmt.Errorf("purge expired proposals: %w", err)
	}
	return tag.RowsAffected(), nil
}
