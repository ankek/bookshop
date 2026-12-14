package enrich

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// MaxBulkEditBooks is the most books one bulk edit may name (FR-030).
const MaxBulkEditBooks = 500

// BulkVisibility resolves book ids through a caller's visible set inside the
// caller's transaction. *postgres.BookStore satisfies it.
type BulkVisibility interface {
	VisibleBookLibraries(ctx context.Context, tx pgx.Tx, user *domain.User, ids []int64) (map[int64]int64, error)
}

// BulkEditInput is one POST /books/metadata/bulk-edit request in service
// terms. Set carries the value keys (BookID and LibraryID are ignored, and its
// Locks and Source are unused); Add and Remove are the set-based list edits;
// Locks the explicit <group>Locked booleans.
type BulkEditInput struct {
	User    *domain.User
	BookIDs []int64
	Set     EditInput
	Add     map[metadata.Group][]string
	Remove  map[metadata.Group][]string
	Locks   map[metadata.Group]bool
}

// BulkEditResult reports what a bulk edit changed. It never carries values.
type BulkEditResult struct {
	// Requested is the number of distinct books named.
	Requested int
	// Updated is the number of books whose value, provenance or lock changed.
	Updated int
	// Fields are the groups written on at least one book, in wire order.
	Fields []metadata.Group
	// Locks are the groups whose lock flag changed on at least one book.
	Locks []metadata.Group
}

// bulkListGroups are the groups add and remove may name.
var bulkListGroups = []metadata.Group{metadata.GroupAuthors, metadata.GroupCategories, metadata.GroupTags}

// BulkEdit applies one edit to many books, all or nothing (FR-030..FR-032):
//
//  1. The whole request is validated first (*ValidationError, or
//     ErrBulkLimitExceeded over MaxBulkEditBooks ids); nothing is read.
//  2. Every id is resolved through the caller's visible books in the
//     transaction; one unknown or invisible id is ErrBookNotFound for the whole
//     request, so existence never leaks (A29).
//  3. Each book is merged as MANUAL (a changed group is auto-locked; a locked
//     group may still be edited, A31). add/remove are set operations matched
//     case-insensitively on trimmed values; adding what is present or removing
//     what is absent is a no-op (A33). Explicit locks win over the auto-lock
//     and may stand alone.
//  4. One batched BooksUpdated per library announces the changed books after
//     the commit.
//
// Books are processed in ascending id order, so concurrent bulk edits lock rows
// in the same order and cannot deadlock.
func (s *Service) BulkEdit(ctx context.Context, in BulkEditInput) (BulkEditResult, error) {
	if len(in.BookIDs) > MaxBulkEditBooks {
		return BulkEditResult{}, ErrBulkLimitExceeded
	}
	values, series, add, remove, details := in.validate()
	if len(details) > 0 {
		return BulkEditResult{}, &ValidationError{Details: details}
	}
	vis, ok := s.Store.(BulkVisibility)
	if !ok {
		return BulkEditResult{}, errors.New("enrich: store cannot resolve visible books")
	}

	ids := slices.Clone(in.BookIDs)
	slices.Sort(ids)
	ids = slices.Compact(ids)

	var (
		res     BulkEditResult
		fields  = map[metadata.Group]bool{}
		locks   = map[metadata.Group]bool{}
		changed map[int64][]int64
	)
	err := s.DB.WithTx(ctx, func(tx postgres.Tx) error {
		res, changed = BulkEditResult{Requested: len(ids)}, map[int64][]int64{}
		clear(fields)
		clear(locks)

		libs, err := vis.VisibleBookLibraries(ctx, tx.Tx, in.User, ids)
		if err != nil {
			return err
		}
		if len(libs) != len(ids) {
			return ErrBookNotFound
		}

		for _, id := range ids {
			st, err := s.Store.ReadMetadataState(ctx, tx.Tx, id)
			if errors.Is(err, postgres.ErrNotFound) {
				return ErrBookNotFound
			}
			if err != nil {
				return err
			}

			vals := make(metadata.Values, len(values)+len(bulkListGroups))
			maps.Copy(vals, values)
			if series != nil {
				v, d := series.resolve(st)
				if len(d) > 0 { // depends on the stored series, so only a book can say
					return &ValidationError{Details: prefixDetails("set", d)}
				}
				vals[metadata.GroupSeries] = v
			}
			for _, g := range bulkListGroups {
				if len(add[g]) == 0 && len(remove[g]) == 0 {
					continue
				}
				// A no-op leaves value, provenance and lock alone (A33): only
				// a list that really changes is merged (and so goes MANUAL).
				if next := editList(st.Current[g].List, add[g], remove[g]); !slices.Equal(next, st.Current[g].List) {
					vals[g] = listValue(next)
				}
			}

			patch, _ := metadata.Merge(st, vals, metadata.ModeManual, metadata.Manual)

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

			if err := s.Store.ApplyMetadataPatch(ctx, tx.Tx, id, patch, postgres.PatchOptions{}); err != nil {
				if errors.Is(err, postgres.ErrNotFound) {
					return ErrBookNotFound
				}
				return err
			}
			if len(lockOnly) > 0 {
				if err := s.Store.SetMetadataLocks(ctx, tx.Tx, id, lockOnly); err != nil {
					return err
				}
			}

			touched := false
			for _, g := range metadata.Groups() {
				after := st.Locked[g]
				if ch, ok := patch[g]; ok {
					fields[g] = true
					touched = true
					after = ch.Locked
				} else if v, ok := lockOnly[g]; ok {
					after = v
				}
				if after != st.Locked[g] {
					locks[g] = true
					touched = true
				}
			}
			if touched {
				res.Updated++
				changed[libs[id]] = append(changed[libs[id]], id)
			}
		}

		if s.Events != nil {
			byLib := changed
			tx.AfterCommit(func() {
				for _, lib := range sortedKeys(byLib) {
					s.Events.BooksUpdated(ctx, lib, byLib[lib]...)
				}
			})
		}
		return nil
	})
	if err != nil {
		return BulkEditResult{}, err
	}
	for _, g := range metadata.Groups() {
		if fields[g] {
			res.Fields = append(res.Fields, g)
		}
		if locks[g] {
			res.Locks = append(res.Locks, g)
		}
	}
	return res, nil
}

// validate checks everything that needs no stored state and returns the
// incoming values, the series assembly, the normalised add and remove lists and
// one detail per problem.
func (in BulkEditInput) validate() (metadata.Values, *seriesEdit, map[metadata.Group][]string, map[metadata.Group][]string, []string) {
	var details []string
	if len(in.BookIDs) == 0 {
		details = append(details, "bookIds: at least one id is required")
	}
	for _, id := range in.BookIDs {
		if id < 1 {
			details = append(details, "bookIds: ids must be positive")
			break
		}
	}

	values, series, d := in.Set.values()
	details = append(details, prefixDetails("set", d)...)

	norm := func(block string, src map[metadata.Group][]string) map[metadata.Group][]string {
		out := map[metadata.Group][]string{}
		for _, g := range bulkListGroups {
			items, ok := src[g]
			if !ok || len(items) == 0 {
				continue
			}
			clean, err := metadata.ValidateList(items)
			if err != nil {
				details = append(details, block+"."+string(g)+": "+trimErr(err))
				continue
			}
			out[g] = clean
		}
		return out
	}
	add, remove := norm("add", in.Add), norm("remove", in.Remove)

	for _, g := range bulkListGroups {
		if _, set := values[g]; set && (len(add[g]) > 0 || len(remove[g]) > 0) {
			details = append(details, string(g)+": set cannot be combined with add or remove")
		}
		if overlap(add[g], remove[g]) {
			details = append(details, string(g)+": the same value is in both add and remove")
		}
	}

	if len(values) == 0 && series == nil && len(add) == 0 && len(remove) == 0 && len(in.Locks) == 0 && len(details) == 0 {
		details = append(details, "at least one of set, add, remove and locks must not be empty")
	}
	return values, series, add, remove, details
}

func prefixDetails(block string, d []string) []string {
	out := make([]string, len(d))
	for i, s := range d {
		out[i] = block + "." + s
	}
	return out
}

func listKeyOf(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func overlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	seen := make(map[string]bool, len(a))
	for _, s := range a {
		seen[listKeyOf(s)] = true
	}
	for _, s := range b {
		if seen[listKeyOf(s)] {
			return true
		}
	}
	return false
}

// editList returns cur with every add value appended that is not present
// (case-insensitive, trimmed) and every remove value dropped. Order of the
// surviving entries is kept; the stored spelling wins over the added one.
func editList(cur, add, remove []string) []string {
	drop := make(map[string]bool, len(remove))
	for _, s := range remove {
		drop[listKeyOf(s)] = true
	}
	out := make([]string, 0, len(cur)+len(add))
	seen := make(map[string]bool, len(cur)+len(add))
	for _, s := range cur {
		k := listKeyOf(s)
		if drop[k] || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	for _, s := range add {
		k := listKeyOf(s)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, strings.TrimSpace(s))
	}
	return out
}

func listValue(items []string) metadata.Value {
	if len(items) == 0 {
		return metadata.NullValue()
	}
	return metadata.ListValue(items...)
}

func sortedKeys(m map[int64][]int64) []int64 {
	keys := make([]int64, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
