package enrich

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// ErrBookNotFound is returned when the book has no metadata row.
var ErrBookNotFound = errors.New("enrich: book not found")

// ValidationError is a rejected edit request: nothing was written. Details are
// one message per problem, prefixed by the request key ("title: ...").
type ValidationError struct{ Details []string }

func (e *ValidationError) Error() string {
	return "enrich: invalid metadata: " + strings.Join(e.Details, "; ")
}

// Opt is a tri-state request field: absent (zero), null (clear) or a value.
type Opt[T any] struct {
	Set   bool
	Null  bool
	Value T
}

// EditInput is one PUT …/metadata request in service terms. Every field is
// optional; Locks holds the explicit <group>Locked booleans.
type EditInput struct {
	BookID    int64
	LibraryID int64 // the book's library, for the push announcement

	Title         Opt[string]
	Subtitle      Opt[string]
	Authors       Opt[[]string]
	Description   Opt[string]
	Publisher     Opt[string]
	PublishedDate Opt[string]
	SeriesName    Opt[string]
	SeriesNumber  Opt[float64]
	SeriesTotal   Opt[int32]
	ISBN10        Opt[string]
	ISBN13        Opt[string]
	PageCount     Opt[int32]
	Language      Opt[string]
	Categories    Opt[[]string]
	Tags          Opt[[]string]

	Locks map[metadata.Group]bool

	// Source marks the request as the apply of a provider candidate: the
	// values are written as PROVIDER:<id> and are not auto-locked (A30), the
	// external id is stored and the match score is recomputed (R-7, A42).
	Source *ProviderSource
}

// ProviderSource names the provider record a candidate apply came from.
type ProviderSource struct {
	Provider   string
	ExternalID string
}

// maxExternalIDLen bounds a client-supplied external id.
const maxExternalIDLen = 200

func (p ProviderSource) validate() []string {
	var d []string
	if strings.TrimSpace(p.Provider) == "" {
		d = append(d, "source.provider: required")
	}
	id := strings.TrimSpace(p.ExternalID)
	switch {
	case id == "":
		d = append(d, "source.externalId: required")
	case len(id) > maxExternalIDLen || strings.ContainsAny(id, " \t\r\n/?#"):
		d = append(d, "source.externalId: invalid")
	}
	return d
}

// LockChange is one lock flag that changed.
type LockChange struct {
	Group  metadata.Group
	Locked bool
}

// EditResult reports what an edit changed. It never carries values.
type EditResult struct {
	// Fields are the groups whose value or provenance was written, in wire order.
	Fields []metadata.Group
	// Locks are the groups whose lock flag ended up different, in wire order.
	Locks []LockChange
	// SourceApplied is true for a candidate apply: the external id was stored
	// and, when the re-fetch succeeded, the score was rewritten.
	SourceApplied bool
	// MatchScore is the recomputed score, nil when none was written.
	MatchScore *int
}

// Changed reports whether the edit wrote anything.
func (r EditResult) Changed() bool {
	return len(r.Fields) > 0 || len(r.Locks) > 0 || r.SourceApplied
}

// ExternalIDRecorder stores the book's id at a provider in the caller's
// transaction. *postgres.BookStore satisfies it.
type ExternalIDRecorder interface {
	UpsertExternalID(ctx context.Context, q postgres.Execer, bookID int64, provider, externalID string) error
}

// Edit applies a manual single-book edit in one transaction: it validates the
// whole request, reads the state FOR UPDATE, merges the values as MANUAL (a
// changed group is auto-locked; a locked group may still be edited, A31),
// applies explicit lock booleans on top (explicit wins) and announces the
// change after commit. A *ValidationError means nothing was written.
func (s *Service) Edit(ctx context.Context, in EditInput) (EditResult, error) {
	values, series, details := in.values()
	if in.Source != nil {
		details = append(details, in.Source.validate()...)
	}
	if len(details) > 0 {
		return EditResult{}, &ValidationError{Details: details}
	}

	// A candidate apply re-fetches the record before the transaction opens:
	// no network call runs while the book row is locked.
	var (
		src     metadata.Provenance
		fetched *provider.Candidate
	)
	if in.Source != nil {
		var err error
		if src, fetched, err = s.resolveSource(ctx, in.Source); err != nil {
			return EditResult{}, err
		}
	}

	var res EditResult
	err := s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		st, err := s.Store.ReadMetadataState(ctx, tx.Tx, in.BookID)
		if errors.Is(err, postgres.ErrNotFound) {
			return ErrBookNotFound
		}
		if err != nil {
			return err
		}

		if series != nil {
			v, d := series.resolve(st)
			if len(d) > 0 {
				return &ValidationError{Details: d}
			}
			values[metadata.GroupSeries] = v
		}

		var patch metadata.Patch
		if in.Source != nil {
			patch = providerPatch(st, values, src)
		} else {
			patch, _ = metadata.Merge(st, values, metadata.ModeManual, metadata.Manual)
		}

		// Explicit lock booleans win over the auto-lock; a lock for a group
		// that is not in the patch is a lock-only change.
		lockOnly := map[metadata.Group]bool{}
		for _, g := range metadata.Groups() {
			want, ok := in.Locks[g]
			if !ok {
				continue
			}
			if ch, applied := patch[g]; applied {
				ch.Locked = want
				patch[g] = ch
			} else if st.Locked[g] != want {
				lockOnly[g] = want
			}
		}

		opts := postgres.PatchOptions{}
		res = EditResult{}
		if fetched != nil {
			score := metadata.MatchScore(identityOf(st), candidateIdentity(*fetched))
			s16 := int16(score)
			opts = postgres.PatchOptions{SetMatchScore: true, MatchScore: &s16}
			res.MatchScore = &score
		}
		if err := s.Store.ApplyMetadataPatch(ctx, tx.Tx, in.BookID, patch, opts); err != nil {
			if errors.Is(err, postgres.ErrNotFound) {
				return ErrBookNotFound
			}
			return err
		}
		if in.Source != nil {
			rec, ok := s.Store.(ExternalIDRecorder)
			if !ok {
				return errors.New("enrich: store cannot record external ids")
			}
			if err := rec.UpsertExternalID(ctx, tx.Tx, in.BookID, src.ID, strings.TrimSpace(in.Source.ExternalID)); err != nil {
				return err
			}
			res.SourceApplied = true
		}
		if len(lockOnly) > 0 {
			if err := s.Store.SetMetadataLocks(ctx, tx.Tx, in.BookID, lockOnly); err != nil {
				return err
			}
		}

		for _, g := range metadata.Groups() {
			if _, ok := patch[g]; ok {
				res.Fields = append(res.Fields, g)
			}
			after := st.Locked[g]
			if ch, ok := patch[g]; ok {
				after = ch.Locked
			} else if v, ok := lockOnly[g]; ok {
				after = v
			}
			if after != st.Locked[g] {
				res.Locks = append(res.Locks, LockChange{Group: g, Locked: after})
			}
		}

		if res.Changed() && s.Events != nil {
			tx.AfterCommit(func() { s.Events.BooksUpdated(ctx, in.LibraryID, in.BookID) })
		}
		return nil
	})
	if err != nil {
		return EditResult{}, err
	}
	return res, nil
}

// resolveSource validates the provider of a candidate apply and re-fetches the
// record for the score (R-7). An unknown provider is ErrProviderNotFound. A
// known provider that is disabled or whose fetch fails still applies; the
// score is then left unchanged (fetched == nil, A42) and a WARN is logged.
func (s *Service) resolveSource(ctx context.Context, so *ProviderSource) (metadata.Provenance, *provider.Candidate, error) {
	id := strings.TrimSpace(so.Provider)
	reg, err := s.registry(ctx)
	if err != nil {
		return metadata.Provenance{}, nil, err
	}
	if reg == nil || !reg.Known(id) {
		return metadata.Provenance{}, nil, ErrProviderNotFound
	}
	src := metadata.Provider(id)
	p, ok := reg.Get(id)
	if !ok {
		slog.WarnContext(ctx, "candidate apply: provider disabled, match score unchanged", "provider", id)
		return src, nil, nil
	}
	c, err := p.Fetch(ctx, strings.TrimSpace(so.ExternalID))
	if err != nil {
		if ctx.Err() != nil {
			return metadata.Provenance{}, nil, ctx.Err()
		}
		slog.WarnContext(ctx, "candidate apply: re-fetch failed, match score unchanged", "provider", id, "err", err)
		return src, nil, nil
	}
	return src, &c, nil
}

// identityOf is the book's stored identity evidence.
func identityOf(st metadata.State) metadata.Identity {
	return metadata.Identity{
		ISBN:    st.Current[metadata.GroupISBN].Str,
		Title:   st.Current[metadata.GroupTitle].Str,
		Authors: st.Current[metadata.GroupAuthors].List,
	}
}

// providerPatch is the patch of a candidate apply. A human picked these values,
// so they are written over locked and MANUAL groups too, and every group keeps
// its lock (no auto-lock, A30). A value equal to the current one changes
// provenance only when that is EMBEDDED (A19).
func providerPatch(st metadata.State, in metadata.Values, src metadata.Provenance) metadata.Patch {
	patch := metadata.Patch{}
	for _, g := range metadata.Groups() {
		v, ok := in[g]
		if !ok {
			continue
		}
		cur := st.Current[g]
		if v.Equal(cur) {
			if cur.IsEmpty() {
				continue
			}
			if k := st.Sources[g].Kind; k != "" && k != metadata.KindEmbedded {
				continue
			}
		}
		ch := metadata.Change{Value: v, Source: src, Locked: st.Locked[g]}
		if v.IsEmpty() {
			ch.Source = metadata.Provenance{} // an empty group has no source
		}
		patch[g] = ch
	}
	return patch
}

// seriesEdit is the series group assembled from up to three request keys; the
// keys that were not sent keep their stored value, so it needs the state.
type seriesEdit struct {
	name   Opt[string]
	number Opt[float64]
	total  Opt[int32]
}

func (e *seriesEdit) resolve(st metadata.State) (metadata.Value, []string) {
	var cur metadata.Series
	if v := st.Current[metadata.GroupSeries]; !v.IsEmpty() {
		if parsed, err := metadata.ParseSeries(v.Str); err == nil {
			cur = parsed
		}
	}
	if e.name.Set {
		cur.Name = ""
		if !e.name.Null {
			cur.Name = strings.TrimSpace(e.name.Value)
		}
	}
	if e.number.Set {
		cur.Number = nil
		if !e.number.Null {
			n := e.number.Value
			cur.Number = &n
		}
	}
	if e.total.Set {
		cur.Total = nil
		if !e.total.Null {
			t := e.total.Value
			cur.Total = &t
		}
	}
	if cur.Name == "" && (cur.Number != nil || cur.Total != nil) {
		return metadata.Value{}, []string{"seriesName: required when seriesNumber or seriesTotal is set"}
	}
	f, _ := metadata.Lookup(metadata.GroupSeries)
	v, err := f.Validate(cur.Value())
	if err != nil {
		return metadata.Value{}, []string{"series: " + trimErr(err)}
	}
	return v, nil
}

// values validates every request key that needs no stored state and returns
// the incoming Values by group, the series assembly (resolved later, it needs
// the state) and one detail per problem in wire-key order.
func (in EditInput) values() (metadata.Values, *seriesEdit, []string) {
	vals := metadata.Values{}
	var details []string
	bad := func(key string, err error) { details = append(details, key+": "+trimErr(err)) }

	text := func(key string, o Opt[string], g metadata.Group, check func(string) (string, error)) {
		if !o.Set {
			return
		}
		if o.Null {
			vals[g] = metadata.NullValue()
			return
		}
		s, err := check(o.Value)
		if err != nil {
			bad(key, err)
			return
		}
		vals[g] = metadata.StrValue(s)
	}
	list := func(key string, o Opt[[]string], g metadata.Group) {
		if !o.Set {
			return
		}
		if o.Null {
			vals[g] = metadata.NullValue()
			return
		}
		items, err := metadata.ValidateList(o.Value)
		if err != nil {
			bad(key, err)
			return
		}
		vals[g] = metadata.ListValue(items...)
	}

	if in.Title.Set {
		if in.Title.Null {
			details = append(details, "title: must not be null")
		} else if s, err := metadata.ValidateTitle(in.Title.Value); err != nil {
			bad("title", err)
		} else {
			vals[metadata.GroupTitle] = metadata.StrValue(s)
		}
	}
	short := func(s string) (string, error) { return metadata.ValidateOptionalText(s, metadata.MaxShortText) }
	text("subtitle", in.Subtitle, metadata.GroupSubtitle, short)
	list("authors", in.Authors, metadata.GroupAuthors)
	text("description", in.Description, metadata.GroupDescription, metadata.ValidateDescription)
	text("publisher", in.Publisher, metadata.GroupPublisher, short)
	text("publishedDate", in.PublishedDate, metadata.GroupPublishedDate, func(s string) (string, error) {
		if strings.TrimSpace(s) == "" {
			return "", nil
		}
		return metadata.ValidatePublishedDate(strings.TrimSpace(s))
	})

	var series *seriesEdit
	if in.SeriesName.Set || in.SeriesNumber.Set || in.SeriesTotal.Set {
		series = &seriesEdit{name: in.SeriesName, number: in.SeriesNumber, total: in.SeriesTotal}
		if in.SeriesName.Set && !in.SeriesName.Null {
			if _, err := short(in.SeriesName.Value); err != nil {
				bad("seriesName", err)
			}
		}
		if in.SeriesNumber.Set && !in.SeriesNumber.Null {
			if err := metadata.ValidateSeriesNumber(in.SeriesNumber.Value); err != nil {
				bad("seriesNumber", err)
			}
		}
		if in.SeriesTotal.Set && !in.SeriesTotal.Null && in.SeriesTotal.Value < 0 {
			details = append(details, "seriesTotal: must not be negative")
		}
	}

	if isbn, ok, errs := in.isbn(); len(errs) > 0 {
		details = append(details, errs...)
	} else if ok {
		vals[metadata.GroupISBN] = isbn
	}

	if in.PageCount.Set {
		switch {
		case in.PageCount.Null:
			vals[metadata.GroupPageCount] = metadata.NullValue()
		default:
			if err := metadata.ValidatePageCount(int(in.PageCount.Value)); err != nil {
				bad("pageCount", err)
			} else {
				vals[metadata.GroupPageCount] = metadata.StrValue(strconv.Itoa(int(in.PageCount.Value)))
			}
		}
	}
	text("language", in.Language, metadata.GroupLanguage, func(s string) (string, error) {
		if strings.TrimSpace(s) == "" {
			return "", nil
		}
		return metadata.ValidateLanguage(strings.TrimSpace(s))
	})
	list("categories", in.Categories, metadata.GroupCategories)
	list("tags", in.Tags, metadata.GroupTags)

	return vals, series, details
}

// isbn folds isbn10 and isbn13 into the single ISBN group (its ISBN-13). A
// non-null key sets the group; two non-null keys must agree; only nulls clear
// it. ok is false when neither key was sent.
func (in EditInput) isbn() (v metadata.Value, ok bool, errs []string) {
	if !in.ISBN10.Set && !in.ISBN13.Set {
		return metadata.Value{}, false, nil
	}
	var d10, d13 string
	if in.ISBN10.Set && !in.ISBN10.Null {
		d, err := metadata.ISBN10To13(in.ISBN10.Value)
		if err != nil {
			errs = append(errs, "isbn10: "+trimErr(err))
		}
		d10 = d
	}
	if in.ISBN13.Set && !in.ISBN13.Null {
		d, err := metadata.ValidISBN13(in.ISBN13.Value)
		if err != nil {
			errs = append(errs, "isbn13: "+trimErr(err))
		}
		d13 = d
	}
	if len(errs) > 0 {
		return metadata.Value{}, false, errs
	}
	switch {
	case d10 != "" && d13 != "" && d10 != d13:
		return metadata.Value{}, false, []string{"isbn13: does not match isbn10"}
	case d13 != "":
		return metadata.StrValue(d13), true, nil
	case d10 != "":
		return metadata.StrValue(d10), true, nil
	}
	return metadata.NullValue(), true, nil
}

// trimErr drops the engine's "metadata: " prefix from a validator error.
func trimErr(err error) string {
	return strings.TrimPrefix(fmt.Sprint(err), "metadata: ")
}
