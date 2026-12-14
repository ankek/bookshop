// Package handler holds the HTTP handlers.
package handler

import (
	"maps"
	"strings"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

// watchHealthToDTO maps the watcher's state onto the wire. A nil src (no
// watcher wired) or an unknown library reports disabled/OFF. The mode falls
// back to the library's configured mode when the watcher does not know it.
func watchHealthToDTO(lib *domain.Library, src WatchHealthSource) dto.WatchHealth {
	h := watcher.LibraryHealth{Mechanism: watcher.MechanismOff, Reachable: true}
	if src != nil {
		h = src.Health(lib.ID)
	}
	out := dto.WatchHealth{Enabled: h.Enabled, Mode: h.Mode, Mechanism: h.Mechanism}
	if out.Mode == "" {
		out.Mode = string(lib.WatchMode)
	}
	if out.Mode == "" {
		out.Mode = string(domain.DefaultWatchMode)
	}
	if out.Mechanism == "" {
		out.Mechanism = watcher.MechanismOff
	}
	if h.FallbackReason != "" {
		r := h.FallbackReason
		out.FallbackReason = &r
	}
	return out
}

// userToDTO maps a domain user onto the wire type.
//
// Permissions is completed so every known capability appears as a key even
// when false: the settings screen binds checkboxes to them, and a missing key
// renders as an unchecked box that cannot be checked.
func userToDTO(u *domain.User) dto.User {
	perms := make(map[string]bool, len(domain.AllPermissions))
	for _, p := range domain.AllPermissions {
		perms[string(p)] = u.Admin || u.Permissions.Has(p)
	}

	ids := u.LibraryIDs
	if ids == nil {
		ids = []int64{}
	}

	return dto.User{
		ID:          u.ID,
		Username:    u.Username,
		Email:       u.Email,
		Admin:       u.Admin,
		Permissions: perms,
		LibraryIDs:  ids,
		CreatedAt:   dto.NewTime(u.CreatedAt),
		UpdatedAt:   dto.NewTime(u.UpdatedAt),
	}
}

// permissionsFromDTO converts the wire map to the domain list, rejecting
// unknown capability names rather than silently dropping them. A retired
// capability (domain.LegacyPermission) is the exception: a client that still
// sends one is not refused, the key is just ignored.
func permissionsFromDTO(m map[string]bool) ([]domain.Permission, error) {
	var out []domain.Permission
	for name, granted := range m {
		p := domain.Permission(name)
		if !granted || domain.LegacyPermission(p) {
			continue
		}
		if !domain.ValidPermission(p) {
			return nil, errUnknownPermission(name)
		}
		out = append(out, p)
	}
	return out, nil
}

// libraryToDTO maps a domain library onto the wire type.
func libraryToDTO(l *domain.Library, bookCount int64) dto.Library {
	paths := make([]dto.LibraryPath, 0, len(l.Paths))
	for _, p := range l.Paths {
		paths = append(paths, dto.LibraryPath{ID: p.ID, Path: p.Path})
	}

	allowed := make([]string, 0, len(l.AllowedFormats))
	for _, t := range l.AllowedFormats {
		allowed = append(allowed, string(t))
	}
	priority := make([]string, 0, len(l.FormatPriority))
	for _, t := range l.FormatPriority {
		priority = append(priority, string(t))
	}

	return dto.Library{
		ID:                  l.ID,
		Name:                l.Name,
		Paths:               paths,
		OrganizationMode:    string(l.OrganizationMode),
		AllowedFormats:      allowed,
		FormatPriority:      priority,
		Watch:               l.Watch,
		WatchMode:           string(l.WatchMode),
		PollIntervalSeconds: l.PollIntervalSeconds,
		FileNamingPattern:   l.FileNamingPattern,
		ScanArchives:        l.ScanArchives,
		BookCount:           bookCount,
		CreatedAt:           dto.NewTime(l.CreatedAt),
	}
}

// bookToDTO maps a domain book onto the wire type.
//
// Nullable fields stay pointers so they serialize as explicit null, as Jackson
// emitted; the collections are normalized to empty slices rather than nil so
// they serialize as [] and not null. Both halves matter: the Angular detail
// view binds to the keys, and its list rendering iterates the arrays
// (api-structure.md §1).
func bookToDTO(b *domain.Book, priority []domain.FileType) dto.Book {
	primary := b.PrimaryFile(priority)

	files := make([]dto.BookFile, 0, len(b.Files))
	for i := range b.Files {
		f := &b.Files[i]
		files = append(files, dto.BookFile{
			ID:               f.ID,
			FileName:         f.FileName,
			FileSubPath:      f.FileSubPath,
			FileType:         string(f.FileType),
			SizeBytes:        f.SizeBytes,
			Primary:          primary != nil && primary.ID == f.ID,
			DRMProtected:     f.DRMProtected,
			ArchiveEntryPath: f.ArchiveEntry,
		})
	}

	return dto.Book{
		ID:        b.ID,
		LibraryID: b.LibraryID,
		Metadata: dto.BookMetadata{
			Title:          b.Metadata.Title,
			Subtitle:       b.Metadata.Subtitle,
			Authors:        emptyIfNil(b.Metadata.Authors),
			Description:    b.Metadata.Description,
			Publisher:      b.Metadata.Publisher,
			PublishedDate:  dto.PtrTime(b.Metadata.PublishedDate),
			SeriesName:     b.Metadata.SeriesName,
			SeriesNumber:   b.Metadata.SeriesNumber,
			SeriesTotal:    b.Metadata.SeriesTotal,
			ISBN10:         b.Metadata.ISBN10,
			ISBN13:         b.Metadata.ISBN13,
			PageCount:      b.Metadata.PageCount,
			Language:       b.Metadata.Language,
			Categories:     emptyIfNil(b.Metadata.Categories),
			Tags:           emptyIfNil(b.Metadata.Tags),
			CoverUpdatedAt: dto.PtrTime(b.Metadata.CoverUpdatedAt),

			TitleLocked:         b.Metadata.TitleLocked,
			SubtitleLocked:      b.Metadata.SubtitleLocked,
			AuthorsLocked:       b.Metadata.AuthorsLocked,
			DescriptionLocked:   b.Metadata.DescriptionLocked,
			PublisherLocked:     b.Metadata.PublisherLocked,
			PublishedDateLocked: b.Metadata.PublishedDateLocked,
			SeriesLocked:        b.Metadata.SeriesLocked,
			ISBNLocked:          b.Metadata.ISBNLocked,
			PageCountLocked:     b.Metadata.PageCountLocked,
			LanguageLocked:      b.Metadata.LanguageLocked,
			CategoriesLocked:    b.Metadata.CategoriesLocked,
			TagsLocked:          b.Metadata.TagsLocked,
			CoverLocked:         b.Metadata.CoverLocked,
			AllLocked:           b.Metadata.AllLocked(),
			FieldSources:        fieldSourcesToDTO(&b.Metadata),
			MetadataMatchScore:  matchScoreToDTO(b.Metadata.MatchScore),
			ExternalIDs:         externalIDsToDTO(b.Metadata.ExternalIDs),
		},
		Files:   files,
		Deleted: b.Deleted,
		AddedAt: dto.NewTime(b.AddedAt),
	}
}

// sourceEmbedded is the wire provenance of a non-empty group with no stored
// source: the store records no key for values the scanner extracted
// (data-model.md, "missing key = embedded-or-empty").
const sourceEmbedded = "EMBEDDED"

// fieldSourcesToDTO renders the provenance of all 13 lock groups: null for an
// empty group (whatever source was recorded), the stored source otherwise, and
// EMBEDDED for a non-empty group without one. Emptiness follows the store's
// rules: blank strings, empty lists, an all-null series, no cover.
func fieldSourcesToDTO(m *domain.BookMetadata) dto.FieldSources {
	src := func(group metadata.Group, nonEmpty bool) *string {
		if !nonEmpty {
			return nil
		}
		s, ok := m.FieldSources[string(group)]
		if !ok || s == "" {
			s = sourceEmbedded
		}
		return &s
	}
	return dto.FieldSources{
		Title:         src(metadata.GroupTitle, hasText(&m.Title)),
		Subtitle:      src(metadata.GroupSubtitle, hasText(m.Subtitle)),
		Authors:       src(metadata.GroupAuthors, hasItems(m.Authors)),
		Description:   src(metadata.GroupDescription, hasText(m.Description)),
		Publisher:     src(metadata.GroupPublisher, hasText(m.Publisher)),
		PublishedDate: src(metadata.GroupPublishedDate, m.PublishedDate != nil),
		Series:        src(metadata.GroupSeries, hasText(m.SeriesName) || m.SeriesNumber != nil || m.SeriesTotal != nil),
		ISBN:          src(metadata.GroupISBN, hasText(m.ISBN10) || hasText(m.ISBN13)),
		PageCount:     src(metadata.GroupPageCount, m.PageCount != nil),
		Language:      src(metadata.GroupLanguage, hasText(m.Language)),
		Categories:    src(metadata.GroupCategories, hasItems(m.Categories)),
		Tags:          src(metadata.GroupTags, hasItems(m.Tags)),
		Cover:         src(metadata.GroupCover, m.CoverUpdatedAt != nil),
	}
}

func hasText(p *string) bool { return p != nil && strings.TrimSpace(*p) != "" }

func hasItems(items []string) bool {
	for _, s := range items {
		if strings.TrimSpace(s) != "" {
			return true
		}
	}
	return false
}

func matchScoreToDTO(p *int16) *int {
	if p == nil {
		return nil
	}
	v := int(*p)
	return &v
}

// externalIDsToDTO always returns a map so the key serializes as {} and never
// as null.
func externalIDsToDTO(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}

// taskToDTO maps a domain task onto the wire type.
func taskToDTO(t *domain.Task) dto.Task {
	return dto.Task{
		ID:        t.ID,
		Type:      string(t.Type),
		Status:    string(t.Status),
		LibraryID: t.LibraryID,
		Progress: dto.TaskProgress{
			Processed:   t.Progress.Processed,
			Total:       t.Progress.Total,
			CurrentFile: t.Progress.CurrentFile,
		},
		StartedAt:  dto.NewTime(t.StartedAt),
		FinishedAt: dto.PtrTime(t.FinishedAt),
		Error:      t.Error,
	}
}

func emptyIfNil(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}
