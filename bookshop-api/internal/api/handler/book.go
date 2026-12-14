package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/dto"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	"github.com/bookshop-app/bookshop/internal/archive"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/pathx"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

// BookRepo is the book storage the handler reads.
type BookRepo interface {
	List(ctx context.Context, user *domain.User, f postgres.BookFilter, orderBy string, limit, offset int32) ([]*domain.Book, int64, error)
	ByID(ctx context.Context, user *domain.User, id int64) (*domain.Book, error)
	FileByID(ctx context.Context, user *domain.User, bookID, fileID int64) (*domain.BookFile, error)
	SoftDeleteBook(ctx context.Context, id int64) ([]postgres.Promotion, error)
	PurgeBook(ctx context.Context, id int64) ([]postgres.Promotion, error)
	CoverHash(ctx context.Context, bookID int64) (string, error)
	// HiddenCopyCounts maps keeper ids to their hidden-copy counts in one
	// query (A25).
	HiddenCopyCounts(ctx context.Context, ids []int64) (map[int64]int, error)
	// Copies lists a keeper's non-deleted hidden copies with their files.
	Copies(ctx context.Context, keeperID int64) ([]domain.BookCopy, error)
	// CopyFileByID reads a hidden copy's file through its live keeper (A46).
	CopyFileByID(ctx context.Context, user *domain.User, copyID, keeperID, fileID int64) (*domain.BookFile, error)
}

// ReadStatusLookup resolves a user's read status for many books at once, so a
// page of books costs one query rather than one per book, and records changes.
type ReadStatusLookup interface {
	SetStatus(ctx context.Context, userID, bookID int64, status postgres.ReadStatus) error
	StatusesFor(ctx context.Context, userID int64, bookIDs []int64) (map[int64]postgres.ReadStatus, error)
}

// CoverReader reads a stored cover image.
type CoverReader interface {
	Open(bookID int64) (*os.File, os.FileInfo, error)
	Remove(bookID int64) error
}

// LibraryLookup resolves a library's format priority, which decides which of a
// book's files is the primary one.
type LibraryLookup interface {
	ByID(ctx context.Context, id int64) (*domain.Library, error)
}

// BookEvents announces committed book changes to push clients. Optional.
type BookEvents interface {
	BooksAdded(ctx context.Context, libraryID int64, bookIDs ...int64)
	BooksRemoved(ctx context.Context, libraryID int64, bookIDs ...int64)
}

// FileSuppressor pauses watcher events for paths the app is about to change
// itself. *watcher.Suppressor satisfies it. Paths are library-root-relative
// (book_files.file_sub_path form).
type FileSuppressor interface {
	Suppress(libraryID int64, paths []string, fn func() error) error
}

// Book serves book browsing, detail, download, deletion, and cover media.
type Book struct {
	Books     BookRepo
	Libraries LibraryLookup
	// ReadStatus supplies the caller's readStatus on the book resource. When
	// nil every book reads UNREAD.
	ReadStatus ReadStatusLookup
	Covers     CoverReader
	Paths      *pathx.Resolver
	// Archives streams entries of zip archives for downloads. Nil makes every
	// archive entry a 404 (archive support is not wired).
	Archives      *archive.Opener
	Signer        *auth.Signer
	CoverTokenTTL time.Duration
	// Events is optional; nil disables push announcements.
	Events BookEvents
	// Health is optional; when set, a keeper promotion refreshes the
	// library-health frame (FR-037).
	Health DuplicateHealthEvents
	// Suppressor is optional; when set, deleting a book's files runs under it
	// so the watcher does not see the app's own deletions as external ones.
	Suppressor FileSuppressor
}

// RenderBooks implements push.BookRenderer: the book resource as clients get
// it from GET /books/{id}. The recipient is accepted so per-user fields
// (readStatus) can be added without changing the push layer.
func (h *Book) RenderBooks(ctx context.Context, recipient *domain.User, books []*domain.Book) ([]json.RawMessage, error) {
	dtos, err := h.toDTOs(ctx, recipient, books)
	if err != nil {
		return nil, err
	}
	out := make([]json.RawMessage, 0, len(dtos))
	for i := range dtos {
		raw, err := json.Marshal(dtos[i])
		if err != nil {
			return nil, err
		}
		out = append(out, raw)
	}
	return out, nil
}

func (h *Book) announceRemoved(ctx context.Context, b *domain.Book) {
	if h.Events != nil {
		h.Events.BooksRemoved(ctx, b.LibraryID, b.ID)
	}
}

// announcePromotions runs after a delete committed a keeper handover (FR-028):
// each promotion is audited with the system actor (the user's own delete row is
// separate), the promoted book is pushed as book-add and the library-health
// frame is refreshed (FR-037).
func (h *Book) announcePromotions(r *http.Request, libraryID int64, promotions []postgres.Promotion) {
	if len(promotions) == 0 {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	store, _ := ctx.Value(auditStoreKey{}).(auditlog.Store)
	promoted := make([]int64, 0, len(promotions))
	for _, p := range promotions {
		promoted = append(promoted, p.NewKeeper)
		if store != nil {
			appendAudit(ctx, store, auditlog.Entry{
				Action:  auditlog.ActionBookDuplicateKeeperChange,
				Actor:   "system",
				Details: auditlog.KeeperLostDetails(p.OldKeeper, p.NewKeeper, p.Repointed),
			})
		}
	}
	if h.Events != nil {
		h.Events.BooksAdded(ctx, libraryID, promoted...)
	}
	if h.Health != nil {
		h.Health.LibraryHealthChanged(ctx, libraryID)
	}
}

// List is GET /api/v1/books.
func (h *Book) List(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	page, err := httpx.ParsePageRequest(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	orderBy, err := page.OrderBy(postgres.BookSortFields, "lower(m.title)")
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	filter, err := parseBookFilter(r, user)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	books, total, err := h.Books.List(r.Context(), user, filter, orderBy, page.Limit(), page.Offset())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	out, err := h.toDTOs(r.Context(), user, books)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, httpx.NewPage(out, page, total))
}

// Get is GET /api/v1/books/{id}.
func (h *Book) Get(w http.ResponseWriter, r *http.Request) {
	book, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	priority, err := h.formatPriority(r.Context(), book.LibraryID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out := bookToDTO(book, priority)
	statuses, err := h.readStatuses(r.Context(), middleware.MustUser(r.Context()), []*domain.Book{book})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out.ReadStatus = statuses[book.ID]
	counts, err := h.Books.HiddenCopyCounts(r.Context(), []int64{book.ID})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out.HiddenCopyCount = counts[book.ID]
	httpx.WriteJSON(w, r, http.StatusOK, out)
}

// Delete is DELETE /api/v1/books/{id}?deleteFiles=false.
//
// A paired operation (input.md §5): the destructive half is opt-in through an
// explicit parameter, it is refused under safe mode, it is audited, and the
// non-destructive default soft-deletes so a returning file restores the book
// with its history.
func (h *Book) Delete(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	book, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	deleteFiles, err := boolParam(r, "deleteFiles", false)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	if deleteFiles && h.Paths.ReadOnly() {
		// Under safe mode the action is absent from the interface, not merely
		// disabled — but a request constructed by hand still has to be refused
		// (input.md §2B).
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrStorageReadOnly,
			"Storage is in read-only mode; files cannot be deleted"))
		return
	}

	// Nothing inside a zip is ever deleted from disk (FR-038): the entry's
	// FileSubPath is the zip itself, shared with other books. All or nothing,
	// so the loose files of a mixed book are kept too.
	if deleteFiles && book.HasArchiveEntry() {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrArchiveEntryNotDeletable,
			"Books inside a zip archive cannot be deleted from disk"))
		return
	}

	if !deleteFiles {
		promotions, err := h.Books.SoftDeleteBook(r.Context(), book.ID)
		if err != nil {
			httpx.WriteError(w, r, bookError(err))
			return
		}
		audit(r, auditlog.ActionBookDelete, "bookId", book.ID, "deleteFiles", false)
		h.announceRemoved(r.Context(), book)
		h.announcePromotions(r, book.LibraryID, promotions)
		httpx.WriteNoContent(w)
		return
	}

	// Files first, then the row: a crash between the two leaves a book whose
	// files are gone, which the next scan reconciles. The reverse order would
	// leave orphaned files that nothing points at.
	if err := h.removeFiles(r, book); err != nil {
		if errors.Is(err, errArchiveEntry) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrArchiveEntryNotDeletable,
				"Books inside a zip archive cannot be deleted from disk"))
			return
		}
		httpx.WriteError(w, r, httpx.WrapError(httpx.ErrInternal, "Could not delete file", err))
		return
	}

	promotions, err := h.Books.PurgeBook(r.Context(), book.ID)
	if err != nil {
		httpx.WriteError(w, r, bookError(err))
		return
	}
	if err := h.Covers.Remove(book.ID); err != nil {
		httpx.WriteError(w, r, httpx.WrapError(httpx.ErrInternal, "Could not delete cover", err))
		return
	}

	audit(r, auditlog.ActionBookDelete, "bookId", book.ID, "deleteFiles", true, "user", user.Username)
	h.announceRemoved(r.Context(), book)
	h.announcePromotions(r, book.LibraryID, promotions)
	httpx.WriteNoContent(w)
}

// removeFiles deletes the book's files from disk and audits each one, under
// the watcher suppressor when one is wired.
func (h *Book) removeFiles(r *http.Request, book *domain.Book) error {
	// Scan every file first: the loose file may precede the entry row.
	if err := guardNoArchiveEntry(book); err != nil {
		return err
	}
	remove := func() error {
		for i := range book.Files {
			if err := h.Paths.Remove(pathx.RootLibrary, book.Files[i].FileSubPath); err != nil {
				return err
			}
			audit(r, auditlog.ActionBookFileDelete, "bookId", book.ID, "path", book.Files[i].FileSubPath)
		}
		return nil
	}
	if h.Suppressor == nil {
		return remove()
	}
	paths := make([]string, 0, len(book.Files))
	for i := range book.Files {
		paths = append(paths, book.Files[i].FileSubPath)
	}
	return h.Suppressor.Suppress(book.LibraryID, paths, remove)
}

// Download is GET /api/v1/books/{id}/download — the book's primary file.
func (h *Book) Download(w http.ResponseWriter, r *http.Request) {
	book, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	priority, err := h.formatPriority(r.Context(), book.LibraryID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	file := book.PrimaryFile(priority)
	if file == nil {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrFileNotFound, "Book has no file"))
		return
	}
	h.serveFile(w, r, file)
}

// DownloadFile is GET /api/v1/books/{id}/files/{fileId}/download[?keeper=K].
//
// Without keeper the book must be visible, so a hidden copy is a never-existing
// id (FR-023). With keeper, a malformed value is 400 before any lookup (A36);
// a book that is not visible then falls back to CopyFileByID, which serves the
// copy's file only through its live, visible keeper (FR-031, A46). Every
// refusal is the 404 of a never-existing file.
func (h *Book) DownloadFile(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	var keeperID int64
	var withKeeper bool
	if vals, ok := r.URL.Query()["keeper"]; ok {
		withKeeper = true
		id, err := strconv.ParseInt(vals[0], 10, 64)
		if err != nil || id <= 0 {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrValidationFailed, "keeper must be a positive integer"))
			return
		}
		keeperID = id
	}

	bookID, err := int64Param(r, "id", httpx.ErrBookNotFound)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	fileID, err := int64Param(r, "fileId", httpx.ErrFileNotFound)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	file, err := h.Books.FileByID(r.Context(), user, bookID, fileID)
	if errors.Is(err, postgres.ErrNotFound) && withKeeper {
		file, err = h.Books.CopyFileByID(r.Context(), user, bookID, keeperID, fileID)
	}
	if err != nil {
		if errors.Is(err, postgres.ErrNotFound) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrFileNotFound, "No such file"))
			return
		}
		httpx.WriteError(w, r, err)
		return
	}
	h.serveFile(w, r, file)
}

// Copies is GET /api/v1/books/{id}/copies: the hidden copies of a visible
// keeper with their files (FR-030). A hidden or never-existing id is the
// ordinary 404 BOOK_NOT_FOUND (A6); no copies is {"items": []}.
func (h *Book) Copies(w http.ResponseWriter, r *http.Request) {
	book, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	copies, err := h.Books.Copies(r.Context(), book.ID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	priority, err := h.formatPriority(r.Context(), book.LibraryID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, r, http.StatusOK, map[string][]dto.BookCopy{"items": bookCopiesToDTO(copies, priority)})
}

// Cover is GET /api/v1/media/book/{id}/cover — security chain 4.
//
// Chain 4 disables caching headers (api-structure.md §8): the cover URL is
// stable across a metadata refresh, so a cached image would show the old
// artwork indefinitely. The ETag still permits a conditional request, which
// gives revalidation without stale content.
func (h *Book) Cover(w http.ResponseWriter, r *http.Request) {
	// Resolved through the caller's visibility, not by raw id. Chain 4 accepts
	// a plain Bearer token as well as a scoped cover token, and a Bearer
	// caller has passed no per-book check at all by the time it arrives here:
	// opening the cover by id would serve artwork from a library the caller
	// was never granted, while /books/{id} and /books/{id}/cover-token both
	// refuse it. Re-checking also means a revoked assignment takes effect
	// immediately rather than at the expiry of an already-minted token.
	book, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	h.serveCover(w, r, book, "no-store")
}

// serveCover streams the book's cover with the given Cache-Control value.
// Chain 4 passes "no-store"; the OPDS cover routes pass their own policy.
func (h *Book) serveCover(w http.ResponseWriter, r *http.Request, book *domain.Book, cacheControl string) {
	id := book.ID

	f, stat, err := h.Covers.Open(id)
	if err != nil {
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrFileNotFound, "Book has no cover"))
		return
	}
	defer f.Close()

	head := make([]byte, 512)
	n, _ := f.Read(head)
	if _, err := f.Seek(0, 0); err != nil {
		httpx.WriteError(w, r, httpx.WrapError(httpx.ErrInternal, "Could not read cover", err))
		return
	}

	if hash, err := h.Books.CoverHash(r.Context(), id); err == nil && hash != "" {
		w.Header().Set("ETag", `"`+hash+`"`)
	}
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("Content-Type", cover.ContentType(head[:n]))

	http.ServeContent(w, r, "", stat.ModTime(), f)
}

// CoverToken is GET /api/v1/books/{id}/cover-token.
//
// Mints the scoped token the cover URL carries in its query string. It is
// deliberately a separate call rather than a field on the book resource: the
// token expires in minutes and a book list cached by the client for longer
// than that would hand out URLs that no longer work.
func (h *Book) CoverToken(w http.ResponseWriter, r *http.Request) {
	user := middleware.MustUser(r.Context())

	// Minting goes through the same visibility check as reading the book, so a
	// token cannot be obtained for a library the caller was not granted.
	book, err := h.load(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	token, err := h.Signer.Issue(user.ID, auth.AudienceCover,
		strconv.FormatInt(book.ID, 10), h.CoverTokenTTL)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}

	httpx.WriteJSON(w, r, http.StatusOK, dto.MediaToken{
		Token:     token,
		ExpiresIn: int64(h.CoverTokenTTL.Seconds()),
	})
}

// serveFile streams a book file with range, ETag, and conditional-request
// support.
//
// http.ServeContent does the whole job — Accept-Ranges, Content-Range, 206,
// If-Range, If-Modified-Since — correctly. Hand-rolled range parsing is where
// e-reader downloads break (input.md §4, HTTP LAYER).
func (h *Book) serveFile(w http.ResponseWriter, r *http.Request, file *domain.BookFile) {
	h.serveFileAs(w, r, file, mimeForType(file.FileType), false)
}

// serveFileAs is serveFile with the Content-Type chosen by the caller: REST
// passes mimeForType, OPDS passes the extension-refined opdsMIME.
func (h *Book) serveFileAs(w http.ResponseWriter, r *http.Request, file *domain.BookFile, contentType string, opds bool) {
	if file.ArchiveEntry != nil {
		h.serveArchiveEntry(w, r, file, contentType, opds)
		return
	}
	f, err := h.Paths.Open(pathx.RootLibrary, file.FileSubPath)
	if err != nil {
		// The row exists but the file is gone: the disk changed under a stale
		// index, which the next scan reconciles.
		httpx.WriteError(w, r, httpx.NewError(httpx.ErrFileNotFound,
			"File is missing from disk"))
		return
	}
	defer f.Close()

	stat, err := f.Stat()
	if err != nil {
		httpx.WriteError(w, r, httpx.WrapError(httpx.ErrInternal, "Could not read file", err))
		return
	}

	w.Header().Set("Content-Disposition", contentDisposition(file.FileName))
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("ETag", fmt.Sprintf(`"%d-%d"`, file.ID, stat.ModTime().UnixNano()))

	http.ServeContent(w, r, file.FileName, stat.ModTime(), f)
}

// load reads the book named by the URL, restricted to what the caller may see.
func (h *Book) load(r *http.Request) (*domain.Book, error) {
	user := middleware.MustUser(r.Context())

	id, err := int64Param(r, "id", httpx.ErrBookNotFound)
	if err != nil {
		return nil, err
	}

	book, err := h.Books.ByID(r.Context(), user, id)
	if err != nil {
		return nil, bookError(err)
	}
	return book, nil
}

// toDTOs maps a page of books, resolving each library's format priority once
// rather than per book.
func (h *Book) toDTOs(ctx context.Context, user *domain.User, books []*domain.Book) ([]dto.Book, error) {
	statuses, err := h.readStatuses(ctx, user, books)
	if err != nil {
		return nil, err
	}
	// One batched query for the whole page (A25). An unwired repo (render-only
	// use such as push tests) reports no hidden copies.
	var hidden map[int64]int
	if h.Books != nil && len(books) > 0 {
		ids := make([]int64, len(books))
		for i, b := range books {
			ids[i] = b.ID
		}
		if hidden, err = h.Books.HiddenCopyCounts(ctx, ids); err != nil {
			return nil, err
		}
	}
	priorities := map[int64][]domain.FileType{}
	out := make([]dto.Book, 0, len(books))

	for _, b := range books {
		priority, ok := priorities[b.LibraryID]
		if !ok {
			var err error
			if priority, err = h.formatPriority(ctx, b.LibraryID); err != nil {
				return nil, err
			}
			priorities[b.LibraryID] = priority
		}
		d := bookToDTO(b, priority)
		d.ReadStatus = statuses[b.ID]
		d.HiddenCopyCount = hidden[b.ID]
		out = append(out, d)
	}
	return out, nil
}

// readStatuses returns the caller's status for each book as its wire string.
// A book with no row, a nil user, or an unwired lookup reads UNREAD.
func (h *Book) readStatuses(ctx context.Context, user *domain.User, books []*domain.Book) (map[int64]string, error) {
	out := make(map[int64]string, len(books))
	for _, b := range books {
		out[b.ID] = string(postgres.ReadStatusUnread)
	}
	if h.ReadStatus == nil || user == nil || len(books) == 0 {
		return out, nil
	}
	ids := make([]int64, len(books))
	for i, b := range books {
		ids[i] = b.ID
	}
	found, err := h.ReadStatus.StatusesFor(ctx, user.ID, ids)
	if err != nil {
		return nil, err
	}
	for id, st := range found {
		out[id] = string(st)
	}
	return out, nil
}

func (h *Book) formatPriority(ctx context.Context, libraryID int64) ([]domain.FileType, error) {
	lib, err := h.Libraries.ByID(ctx, libraryID)
	if err != nil {
		if errors.Is(err, postgres.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return lib.FormatPriority, nil
}

// parseBookFilter reads the filter query parameters.
//
// libraryId is intersected with the caller's assignments rather than trusted:
// asking for a library the user was not granted returns nothing, not that
// library's books.
func parseBookFilter(r *http.Request, user *domain.User) (postgres.BookFilter, error) {
	q := r.URL.Query()

	f := postgres.BookFilter{
		Authors:    q["author"],
		Series:     q["series"],
		Categories: q["category"],
		Languages:  q["language"],
		Search:     strings.TrimSpace(q.Get("search")),
	}

	for _, raw := range q["libraryId"] {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return f, httpx.NewError(httpx.ErrValidationFailed, "libraryId must be a number")
		}
		if !user.CanAccessLibrary(id) {
			return f, httpx.NewError(httpx.ErrLibraryAccessDenied, "Library is not assigned to you")
		}
		f.LibraryIDs = append(f.LibraryIDs, id)
	}

	for _, raw := range q["format"] {
		t := domain.FileType(strings.ToUpper(strings.TrimSpace(raw)))
		if !domain.ValidFileType(t) {
			return f, httpx.NewError(httpx.ErrValidationFailed, "unknown format "+raw)
		}
		f.Formats = append(f.Formats, t)
	}

	for _, raw := range q["readStatus"] {
		st := postgres.ReadStatus(strings.TrimSpace(raw))
		if !st.Valid() {
			return f, httpx.NewError(httpx.ErrValidationFailed, "unknown readStatus "+raw)
		}
		f.ReadStatus = append(f.ReadStatus, string(st))
	}

	if raw := q.Get("matchScoreMax"); raw != "" {
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < 0 || n > 100 {
			return f, httpx.NewError(httpx.ErrValidationFailed, "matchScoreMax must be an integer between 0 and 100")
		}
		f.MatchScoreMax = &n
	}

	return f, nil
}

func int64Param(r *http.Request, name string, notFound httpx.Code) (int64, error) {
	id, err := strconv.ParseInt(chi.URLParam(r, name), 10, 64)
	if err != nil {
		// A non-numeric id is a request for something that cannot exist, so it
		// reports as not-found rather than as a validation failure the client
		// could act on.
		return 0, httpx.NewError(notFound, "No such resource")
	}
	return id, nil
}

func boolParam(r *http.Request, name string, def bool) (bool, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, nil
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return def, httpx.NewError(httpx.ErrValidationFailed, name+" must be true or false")
	}
	return v, nil
}

func bookError(err error) error {
	if errors.Is(err, postgres.ErrNotFound) {
		return httpx.NewError(httpx.ErrBookNotFound, "No such book")
	}
	return err
}

// contentDisposition renders the header with both the ASCII fallback and the
// RFC 5987 encoded form, so a title with non-ASCII characters downloads with
// its real name rather than as a mangled string.
func contentDisposition(name string) string {
	return mime.FormatMediaType("attachment", map[string]string{"filename": name}) +
		"; filename*=UTF-8''" + url.PathEscape(name)
}

var fileMIME = map[domain.FileType]string{
	domain.FileTypePDF:       "application/pdf",
	domain.FileTypeEPUB:      "application/epub+zip",
	domain.FileTypeCBX:       "application/vnd.comicbook+zip",
	domain.FileTypeFB2:       "application/x-fictionbook+xml",
	domain.FileTypeMOBI:      "application/x-mobipocket-ebook",
	domain.FileTypeAZW3:      "application/vnd.amazon.ebook",
	domain.FileTypeAudiobook: "audio/mpeg",
}

func mimeForType(t domain.FileType) string {
	if m, ok := fileMIME[t]; ok {
		return m
	}
	return "application/octet-stream"
}
