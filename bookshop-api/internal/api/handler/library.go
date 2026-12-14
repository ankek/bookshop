package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/duplicates"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
	"github.com/bookshop-app/bookshop/internal/watcher"
)

// LibraryRepo is the library storage the handler needs.
type LibraryRepo interface {
	List(ctx context.Context, user *domain.User) ([]*domain.Library, error)
	ByID(ctx context.Context, id int64) (*domain.Library, error)
	Create(ctx context.Context, p postgres.CreateLibraryParams) (int64, error)
	Update(ctx context.Context, id int64, p postgres.UpdateLibraryParams) error
	Delete(ctx context.Context, id int64) error
	BookCount(ctx context.Context, libraryID int64) (int64, error)
	BookCounts(ctx context.Context, ids []int64) (map[int64]int64, error)
	FileStats(ctx context.Context, libraryID int64) (int64, map[domain.FileType]int64, error)
	ArchiveHealth(ctx context.Context, libraryID int64) (postgres.ArchiveHealth, error)
}

// WatchHealthSource reports a library's watcher state. *watcher.Manager
// satisfies it. Optional: without one every library reports watch disabled.
type WatchHealthSource interface {
	Health(libraryID int64) watcher.LibraryHealth
}

// WatchManager starts, restarts and stops a library's filesystem watch.
// *watcher.Manager satisfies it. Optional on Library; wire only a real
// manager, never a typed-nil pointer.
type WatchManager interface {
	// Sync makes the running watch match lib (start, restart or stop).
	Sync(lib domain.Library) error
	// Remove stops the library's watch (library deleted).
	Remove(libraryID int64)
}

// Library serves library CRUD, health, and the directory picker.
type Library struct {
	Libraries LibraryRepo
	Paths     *pathx.Resolver
	// Watcher is optional (nil: watch.enabled=false, mechanism OFF).
	Watcher WatchHealthSource
	// Manager is optional (nil: library changes do not touch any watch).
	Manager WatchManager
	// Duplicates feeds the health duplicates block (A9). Optional: nil
	// reports zeros.
	Duplicates duplicates.Source
}

// syncWatch applies the library's stored state to the watcher. The database
// change is already committed, so a failure is logged, not returned: the
// library is saved and its health reports the watcher error.
func (h *Library) syncWatch(lib *domain.Library) {
	if h.Manager == nil || lib == nil {
		return
	}
	if err := h.Manager.Sync(*lib); err != nil {
		slog.Warn("library watch sync failed", "library", lib.ID, "error", err)
	}
}

// List is GET /api/v1/libraries.
func (h *Library) List(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	libs, err := h.Libraries.List(r.Context(), user)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	ids := make([]int64, 0, len(libs))
	for _, l := range libs {
		ids = append(ids, l.ID)
	}
	counts, err := h.Libraries.BookCounts(r.Context(), ids)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out := make([]dto.Library, 0, len(libs))
	for _, l := range libs {
		out = append(out, libraryToDTO(l, counts[l.ID]))
	}
	httpx.WriteJSON(w, r, http.StatusOK, out)
}

// Get is GET /api/v1/libraries/{id}.
func (h *Library) Get(w http.ResponseWriter, r *http.Request) {
	lib, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	count, err := h.Libraries.BookCount(r.Context(), lib.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, libraryToDTO(lib, count))
}

// Create is POST /api/v1/libraries.
func (h *Library) Create(w http.ResponseWriter, r *http.Request) {
	var req dto.CreateLibraryRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	params, err := h.validateCreate(req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	id, err := h.Libraries.Create(r.Context(), params)
	if err != nil {
		if errors.Is(err, postgres.ErrConflict) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrLibraryNameTaken,
				"A library with that name already exists"))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}

	lib, err := h.Libraries.ByID(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.syncWatch(lib)
	audit(r, auditlog.ActionLibraryCreate, "libraryId", lib.ID, "name", lib.Name,
		"watch", lib.Watch, "watchMode", string(lib.WatchMode),
		"pollIntervalSeconds", lib.PollIntervalSeconds)
	httpx.WriteJSON(w, r, http.StatusCreated, libraryToDTO(lib, 0))
}

// Update is PUT /api/v1/libraries/{id}.
func (h *Library) Update(w http.ResponseWriter, r *http.Request) {
	lib, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	var req dto.UpdateLibraryRequest
	if err := httpx.DecodeJSON(r, &req); err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	params, err := h.validateUpdate(req)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	if err := h.Libraries.Update(r.Context(), lib.ID, params); err != nil {
		if errors.Is(err, postgres.ErrConflict) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrLibraryNameTaken,
				"A library with that name already exists"))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}

	updated, err := h.Libraries.ByID(r.Context(), lib.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.syncWatch(updated)
	audit(r, auditlog.ActionLibraryUpdate, libraryUpdateAttrs(lib, updated)...)
	count, err := h.Libraries.BookCount(r.Context(), lib.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, libraryToDTO(updated, count))
}

// Delete is DELETE /api/v1/libraries/{id}.
//
// Book rows cascade. Files on disk are never touched: deleting a library
// removes an index, not a collection.
func (h *Library) Delete(w http.ResponseWriter, r *http.Request) {
	lib, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := h.Libraries.Delete(r.Context(), lib.ID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if h.Manager != nil {
		h.Manager.Remove(lib.ID)
	}
	audit(r, auditlog.ActionLibraryDelete, "libraryId", lib.ID, "name", lib.Name)
	httpx.WriteNoContent(w)
}

// libraryUpdateAttrs describes an update for the audit trail: which settings
// changed, and old->new for the watch settings. Values only, never file
// contents or paths.
func libraryUpdateAttrs(before, after *domain.Library) []any {
	attrs := []any{"libraryId", after.ID}
	var changed []string
	if before.Name != after.Name {
		changed = append(changed, "name")
	}
	if !samePaths(before.Paths, after.Paths) {
		changed = append(changed, "paths")
	}
	if before.OrganizationMode != after.OrganizationMode {
		changed = append(changed, "organizationMode")
	}
	if fmt.Sprint(before.AllowedFormats) != fmt.Sprint(after.AllowedFormats) {
		changed = append(changed, "allowedFormats")
	}
	if fmt.Sprint(before.FormatPriority) != fmt.Sprint(after.FormatPriority) {
		changed = append(changed, "formatPriority")
	}
	if !samePtr(before.FileNamingPattern, after.FileNamingPattern) {
		changed = append(changed, "fileNamingPattern")
	}
	if before.ScanArchives != after.ScanArchives {
		changed = append(changed, "scanArchives")
		attrs = append(attrs, "scanArchives", fmt.Sprintf("%t->%t", before.ScanArchives, after.ScanArchives))
	}
	if before.Watch != after.Watch {
		changed = append(changed, "watch")
		attrs = append(attrs, "watch", fmt.Sprintf("%t->%t", before.Watch, after.Watch))
	}
	if before.WatchMode != after.WatchMode {
		changed = append(changed, "watchMode")
		attrs = append(attrs, "watchMode", fmt.Sprintf("%s->%s", before.WatchMode, after.WatchMode))
	}
	if before.PollIntervalSeconds != after.PollIntervalSeconds {
		changed = append(changed, "pollIntervalSeconds")
		attrs = append(attrs, "pollIntervalSeconds",
			fmt.Sprintf("%d->%d", before.PollIntervalSeconds, after.PollIntervalSeconds))
	}
	return append(attrs, "changed", strings.Join(changed, ","))
}

func samePtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func samePaths(a, b []domain.LibraryPath) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Path != b[i].Path {
			return false
		}
	}
	return true
}

// Health is GET /api/v1/libraries/{id}/health.
func (h *Library) Health(w http.ResponseWriter, r *http.Request) {
	lib, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out, err := h.healthFor(r.Context(), lib)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, out)
}

// HealthByID builds the health resource for the push event; it is the same
// document GET /libraries/{id}/health returns.
func (h *Library) HealthByID(ctx context.Context, libraryID int64) (any, error) {
	lib, err := h.Libraries.ByID(ctx, libraryID)
	if err != nil {
		return nil, err
	}
	return h.healthFor(ctx, lib)
}

func (h *Library) healthFor(ctx context.Context, lib *domain.Library) (dto.LibraryHealth, error) {
	bookCount, err := h.Libraries.BookCount(ctx, lib.ID)
	if err != nil {
		return dto.LibraryHealth{}, err
	}
	fileCount, byFormat, err := h.Libraries.FileStats(ctx, lib.ID)
	if err != nil {
		return dto.LibraryHealth{}, err
	}

	archives, err := h.Libraries.ArchiveHealth(ctx, lib.ID)
	if err != nil {
		return dto.LibraryHealth{}, err
	}

	var dup duplicates.Counts
	if h.Duplicates != nil {
		if dup, err = duplicates.Summarize(ctx, h.Duplicates, lib.ID); err != nil {
			return dto.LibraryHealth{}, err
		}
	}

	out := dto.LibraryHealth{
		LibraryID:     lib.ID,
		Reachable:     true,
		Paths:         []dto.PathHealth{},
		BookCount:     bookCount,
		FileCount:     fileCount,
		FilesByFormat: map[string]int64{},
		Watch:         watchHealthToDTO(lib, h.Watcher),
		Archives:      archiveHealthToDTO(archives),
		Duplicates: dto.DuplicateHealth{
			CandidateGroups: dup.CandidateGroups,
			CandidateBooks:  dup.CandidateBooks,
			HiddenBooks:     dup.HiddenBooks,
		},
	}
	for t, n := range byFormat {
		out.FilesByFormat[string(t)] = n
	}

	for _, p := range lib.Paths {
		ph := dto.PathHealth{Path: p.Path}

		abs, resolveErr := h.Paths.Resolve(pathx.RootLibrary, p.Path)
		if resolveErr == nil {
			if info, statErr := os.Stat(abs); statErr == nil && info.IsDir() {
				ph.Exists = true
				ph.Readable = isReadable(abs)
				ph.Writable = !h.Paths.ReadOnly() && isWritable(abs)
			}
		}

		// A library is reachable only if every one of its folders is. An
		// unreachable folder is what the scan guard keys on, so surfacing it
		// here lets the operator see the problem before starting a scan.
		if !ph.Exists || !ph.Readable {
			out.Reachable = false
		}
		out.Paths = append(out.Paths, ph)
	}

	// The mass-disappearance guard latches reachable=false.
	if h.Watcher != nil && !h.Watcher.Health(lib.ID).Reachable {
		out.Reachable = false
	}
	return out, nil
}

// BrowseDirectories is GET /api/v1/filesystem/browse?path=.
//
// The picker only shows paths the server can actually reach, and is rooted at
// the content root. Escape attempts are rejected by the shared resolver, not
// by a check here.
func (h *Library) BrowseDirectories(w http.ResponseWriter, r *http.Request) {
	requested := r.URL.Query().Get("path")
	if requested == "" {
		requested = "."
	}

	abs, err := h.Paths.ResolveExisting(pathx.RootLibrary, requested)
	if err != nil {
		if errors.Is(err, pathx.ErrOutsideRoot) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrPathOutsideRoot,
				"Path is outside the library root"))
			return
		}
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrFileNotFound, "No such directory"))
		return
	}

	entries, err := os.ReadDir(abs)
	if err != nil {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrFileNotFound, "Directory is not readable"))
		return
	}

	rel, err := h.Paths.Rel(pathx.RootLibrary, abs)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out := dto.DirectoryListing{Path: rel, Directories: []dto.DirectoryEntry{}}
	if rel != "." {
		parent := filepath.Dir(rel)
		out.Parent = &parent
	}

	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		out.Directories = append(out.Directories, dto.DirectoryEntry{
			Name: e.Name(),
			Path: filepath.Join(rel, e.Name()),
		})
	}
	sort.Slice(out.Directories, func(i, j int) bool {
		return out.Directories[i].Name < out.Directories[j].Name
	})

	httpx.WriteJSON(w, r, http.StatusOK, out)
}

// load reads the library named by the URL and checks the caller may see it.
//
// A user who was not granted a library gets 403 rather than 404: the library's
// existence is not a secret from an authenticated user, and a distinct code
// makes the misconfiguration diagnosable.
func (h *Library) load(r *http.Request) (*domain.Library, error) {
	return loadLibrary(r, h.Libraries)
}

// loadLibrary reads the library named by the URL and checks the caller may see
// it. Shared with the scan handler so both apply the same assignment check.
func loadLibrary(r *http.Request, repo LibraryRepo) (*domain.Library, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		return nil, httpx.NewError(httpx.ErrValidationFailed, "Library id must be a number")
	}

	user := middleware.MustUser(r.Context())
	if !user.CanAccessLibrary(id) {
		return nil, httpx.NewError(httpx.ErrLibraryAccessDenied, "Library is not assigned to you")
	}

	lib, err := repo.ByID(r.Context(), id)
	if errors.Is(err, postgres.ErrNotFound) {
		return nil, httpx.NewError(httpx.ErrLibraryNotFound, "No such library")
	}
	return lib, err
}

func (h *Library) validateCreate(req dto.CreateLibraryRequest) (postgres.CreateLibraryParams, error) {
	var p postgres.CreateLibraryParams
	var details []string

	if strings.TrimSpace(req.Name) == "" {
		details = append(details, "name must not be empty")
	}
	p.Name = strings.TrimSpace(req.Name)

	if len(req.Paths) == 0 {
		details = append(details, "at least one path is required")
	}
	for _, raw := range req.Paths {
		rel, err := h.confine(raw)
		if err != nil {
			details = append(details, err.Error())
			continue
		}
		p.Paths = append(p.Paths, rel)
	}

	mode := domain.OrganizationMode(req.OrganizationMode)
	if req.OrganizationMode == "" {
		mode = domain.ModeAutoDetect
	}
	if !domain.ValidOrganizationMode(mode) {
		details = append(details, "organizationMode must be BOOK_PER_FILE, BOOK_PER_FOLDER, or AUTO_DETECT")
	}
	p.OrganizationMode = mode

	allowed, err := parseFileTypes(req.AllowedFormats, []domain.FileType{
		domain.FileTypeEPUB, domain.FileTypePDF, domain.FileTypeCBX,
	})
	if err != nil {
		details = append(details, err.Error())
	}
	p.AllowedFormats = allowed

	priority, err := parseFileTypes(req.FormatPriority, []domain.FileType{
		domain.FileTypeEPUB, domain.FileTypePDF,
	})
	if err != nil {
		details = append(details, err.Error())
	}
	p.FormatPriority = priority

	p.Watch = req.Watch
	p.ScanArchives = req.ScanArchives
	p.FileNamingPattern = req.FileNamingPattern

	wm, wd := validateWatchFields(req.WatchMode, req.PollIntervalSeconds)
	details = append(details, wd...)
	p.WatchMode, p.PollIntervalSeconds = wm, req.PollIntervalSeconds

	if len(details) > 0 {
		return p, httpx.NewError(httpx.ErrValidationFailed, "Invalid library").WithDetails(details)
	}
	return p, nil
}

// validateWatchFields checks watchMode and pollIntervalSeconds before they
// reach the database, so its CHECK constraints are never the user-facing error.
func validateWatchFields(mode *string, interval *int32) (*domain.WatchMode, []string) {
	var details []string
	var wm *domain.WatchMode
	if mode != nil {
		m := domain.WatchMode(*mode)
		if !domain.ValidWatchMode(m) {
			details = append(details, "watchMode must be AUTO or POLL")
		} else {
			wm = &m
		}
	}
	if interval != nil && *interval < domain.MinPollIntervalSeconds {
		details = append(details, fmt.Sprintf("pollIntervalSeconds must be at least %d", domain.MinPollIntervalSeconds))
	}
	return wm, details
}

func (h *Library) validateUpdate(req dto.UpdateLibraryRequest) (postgres.UpdateLibraryParams, error) {
	var p postgres.UpdateLibraryParams
	var details []string

	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		if name == "" {
			details = append(details, "name must not be empty")
		}
		p.Name = &name
	}

	if req.Paths != nil {
		if len(req.Paths) == 0 {
			details = append(details, "at least one path is required")
		}
		p.Paths = []string{}
		for _, raw := range req.Paths {
			rel, err := h.confine(raw)
			if err != nil {
				details = append(details, err.Error())
				continue
			}
			p.Paths = append(p.Paths, rel)
		}
	}

	if req.OrganizationMode != nil {
		mode := domain.OrganizationMode(*req.OrganizationMode)
		if !domain.ValidOrganizationMode(mode) {
			details = append(details, "organizationMode must be BOOK_PER_FILE, BOOK_PER_FOLDER, or AUTO_DETECT")
		}
		p.OrganizationMode = &mode
	}

	if req.AllowedFormats != nil {
		types, err := parseFileTypes(req.AllowedFormats, nil)
		if err != nil {
			details = append(details, err.Error())
		}
		p.AllowedFormats = types
	}
	if req.FormatPriority != nil {
		types, err := parseFileTypes(req.FormatPriority, nil)
		if err != nil {
			details = append(details, err.Error())
		}
		p.FormatPriority = types
	}

	p.Watch = req.Watch
	p.ScanArchives = req.ScanArchives
	p.FileNamingPattern = req.FileNamingPattern

	wm, wd := validateWatchFields(req.WatchMode, req.PollIntervalSeconds)
	details = append(details, wd...)
	p.WatchMode, p.PollIntervalSeconds = wm, req.PollIntervalSeconds

	if len(details) > 0 {
		return p, httpx.NewError(httpx.ErrValidationFailed, "Invalid library").WithDetails(details)
	}
	return p, nil
}

// confine validates a submitted path against the content root and returns it
// root-relative for storage.
func (h *Library) confine(raw string) (string, error) {
	abs, err := h.Paths.ResolveExisting(pathx.RootLibrary, raw)
	if err != nil {
		if errors.Is(err, pathx.ErrOutsideRoot) {
			return "", errors.New(raw + " is outside the library root")
		}
		return "", errors.New(raw + " does not exist or is not reachable")
	}

	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return "", errors.New(raw + " is not a directory")
	}
	return h.Paths.Rel(pathx.RootLibrary, abs)
}

func parseFileTypes(in []string, fallback []domain.FileType) ([]domain.FileType, error) {
	if len(in) == 0 {
		return fallback, nil
	}
	out := make([]domain.FileType, 0, len(in))
	for _, s := range in {
		t := domain.FileType(strings.ToUpper(strings.TrimSpace(s)))
		if !domain.ValidFileType(t) {
			return nil, errors.New("unknown file type " + s)
		}
		out = append(out, t)
	}
	return out, nil
}

func isReadable(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()

	// An empty but readable directory returns io.EOF, which is success here.
	if _, err := f.ReadDir(1); err != nil && !errors.Is(err, io.EOF) {
		return false
	}
	return true
}

func isWritable(dir string) bool {
	f, err := os.CreateTemp(dir, pathx.WriteProbePrefix+"*")
	if err != nil {
		return false
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	return true
}

// archiveHealthToDTO maps the store block; Items is never nil (A12).
func archiveHealthToDTO(a postgres.ArchiveHealth) dto.ArchiveHealth {
	out := dto.ArchiveHealth{
		Count: a.Count, Unreadable: a.Unreadable,
		EncryptedEntries: a.Encrypted, SkippedEntries: a.Skipped,
		Items: make([]dto.ArchiveHealthItem, 0, len(a.Items)),
	}
	for _, it := range a.Items {
		item := dto.ArchiveHealthItem{
			SubPath: it.SubPath, Status: string(it.Status),
			Skipped: it.Skipped, Encrypted: it.Encrypted,
		}
		if it.ErrorCode != nil {
			c := string(*it.ErrorCode)
			item.ErrorCode = &c
		}
		out.Items = append(out.Items, item)
	}
	return out
}
