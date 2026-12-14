// Package api wires handlers into the router.
package api

import (
	"net/http"
	"net/netip"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/bookshop-app/bookshop/internal/api/handler"
	"github.com/bookshop-app/bookshop/internal/api/httpx"
	"github.com/bookshop-app/bookshop/internal/api/middleware"
	auditlog "github.com/bookshop-app/bookshop/internal/audit"
	"github.com/bookshop-app/bookshop/internal/auth"
	"github.com/bookshop-app/bookshop/internal/domain"
)

// Deps are the handler dependencies the router wires together.
type Deps struct {
	Auth      *handler.Auth
	System    *handler.System
	Users     *handler.User
	Libraries *handler.Library
	// Duplicates serves /libraries/{id}/duplicates. Nil leaves it unmounted.
	Duplicates *handler.Duplicates
	Scan       *handler.Scan
	Books      *handler.Book
	Catalog    *handler.Catalog
	Tasks      *handler.Task
	// OPDS serves chain 1 (/opds/**). Nil leaves chain 1 unmounted.
	OPDS *handler.OPDS
	// OPDSAuth is chain 1's HTTP Basic middleware.
	OPDSAuth *handler.OPDSAuth
	// AuditLogs serves /audit-logs (admin). Nil leaves the routes unmounted.
	AuditLogs *handler.AuditLogs

	// M2 metadata handlers (contracts/metadata-rest.md, covers.md,
	// refresh-proposals.md, settings-providers.md). Unlike the optional groups
	// above, a nil field does NOT unmount its routes: New substitutes the
	// zero-value handler so every M2 route is always registered behind chain 8
	// and its permission gate (research.md R-3, the T011 matrix relies on it).
	// Metadata serves PUT /books/{id}/metadata and …/metadata/candidates.
	Metadata *handler.Metadata
	// MetadataCover serves POST /books/{id}/cover, …/cover/fetch, …/cover/generate.
	MetadataCover *handler.MetadataCover
	// BulkEdit serves POST /books/metadata/bulk-edit.
	BulkEdit *handler.BulkEdit
	// Enrich serves POST /metadata/refresh and GET /metadata/refresh/{taskId}/summary.
	Enrich *handler.Enrich
	// Proposals serves /metadata/proposals (list, get, apply, reject).
	Proposals *handler.Proposals
	// Providers serves GET /metadata/providers (admin).
	Providers *handler.Providers
	Signer    *auth.Signer
	// RateLimits guards login and refresh. Nil builds the production defaults
	// (10/min, burst 10, no trusted proxies) rather than leaving them open.
	RateLimits *handler.RateLimits
	// TrustedProxies is the TRUSTED_PROXIES list: X-Forwarded-For is honoured
	// for the request log and audit rows only from these peers.
	TrustedProxies []netip.Prefix
	// Audit receives audit rows from handlers. Nil leaves audit() log-only.
	Audit      auditlog.Store
	UserLoader middleware.UserLoader
	// Settings supplies request-scoped defaults such as the page size. Nil is
	// tolerated: every list endpoint then uses the built-in default.
	Settings       middleware.SettingsReader
	AllowedOrigins []string
	// Push is the WebSocket endpoint (push.Hub.Handler). Nil leaves /ws unmounted.
	Push http.Handler
	// SPA serves the embedded web client. Nil until the client is built, in
	// which case unmatched paths 404 instead of falling back.
	SPA http.Handler
}

// New builds the HTTP handler.
//
// Route groups are declared in the same order as the Java app's nine security
// chains (reverse-engineering.md §4). The ordering is load-bearing: a route
// that lands in the wrong group gets the wrong authentication, which is the
// most likely security regression in the rewrite. Deferred groups are
// reserved as comments rather than omitted, so the next milestone adds a
// handler rather than rediscovering where it belongs.
func New(d Deps) http.Handler {
	r := chi.NewRouter()

	rl := d.RateLimits
	if rl == nil {
		rl = handler.NewRateLimits(handler.RateLimitConfig{
			LoginPerMinute: 10, LoginBurst: 10, RefreshPerMinute: 10, RefreshBurst: 10,
			TrustedProxies: d.TrustedProxies,
		})
	}

	r.Use(middleware.WithClientIP(d.TrustedProxies))
	r.Use(middleware.Recover)
	r.Use(middleware.RequestLog)
	r.Use(handler.WithAuditStore(d.Audit))
	r.Use(middleware.CORS(d.AllowedOrigins))

	// --- /ws: WebSocket push, OUTSIDE chain 8 ---------------------------------
	//
	// A browser cannot set an Authorization header on a WebSocket upgrade, and a
	// token in the URL would leak into logs. The equivalent of chain 8 is
	// first-frame auth: the handler checks the Origin on upgrade, then requires
	// {"type":"auth","token":<access JWT>} within the auth timeout and verifies
	// it (same signer, access audience) before any topic can be subscribed;
	// anything else closes with 4401. Per-event delivery then re-checks the
	// user's library/admin state (contracts/ws-push.md), and revoked or deleted
	// users are disconnected. Do not wrap this route in RequireAuth.
	if d.Push != nil {
		r.Get("/ws", d.Push.ServeHTTP)
	}

	// --- Chain 1: /opds/** — HTTP Basic, account username + password -------
	//
	// Top-level, outside /api/v1 (spec 007 FR-1), so a reader is pointed at
	// <host>/opds/. Every response here, errors included, is text/plain or
	// Atom, never the JSON error shape, and an unmatched /opds/* path hits the
	// catch-all below rather than the SPA. "/opds" without the slash is served
	// by the same subrouter as "/opds/" (chi mounts both). /api/v1/opds is
	// gone (A1): it falls through to the /api JSON 404. /api/v2/opds/** is
	// reserved for OPDS 2.0 and, like the shelf feed paths (/opds/shelf/**),
	// is not mounted yet. Mounted only together with its authentication, so a
	// wiring gap can never expose the catalog unauthenticated.
	if d.OPDS != nil && d.OPDSAuth != nil {
		r.Route("/opds", func(r chi.Router) {
			r.Use(d.OPDSAuth.Middleware())
			feed := func(pattern string, h http.HandlerFunc) {
				r.Get(pattern, h)
				r.Head(pattern, h)
			}
			feed("/", d.OPDS.Root)
			feed("/recent", d.OPDS.Recent)
			feed("/books", d.OPDS.All)
			feed("/random", d.OPDS.Random)
			feed("/authors", d.OPDS.Authors)
			feed("/authors/{id}", d.OPDS.AuthorBooks)
			feed("/series", d.OPDS.SeriesList)
			feed("/series/{name}", d.OPDS.SeriesBooks)
			feed("/libraries", d.OPDS.LibraryList)
			feed("/libraries/{id}", d.OPDS.LibraryBooks)
			feed("/formats", d.OPDS.Formats)
			feed("/formats/{type}", d.OPDS.FormatBooks)
			feed("/status", d.OPDS.Statuses)
			feed("/status/{status}", d.OPDS.StatusBooks)
			feed("/search.xml", d.OPDS.SearchDescription)
			feed("/search", d.OPDS.Search)
			feed("/books/{id}/cover", d.OPDS.Cover)
			feed("/books/{id}/thumbnail", d.OPDS.Cover)
			feed("/books/{id}/files/{fileId}/download", d.OPDS.Download)
			// The catch-all keeps the subrouter's handler chain (and so
			// the authentication above) in front of every other path.
			r.Get("/*", handler.OPDSNotFound)
			r.Head("/*", handler.OPDSNotFound)
			r.MethodNotAllowed(handler.OPDSMethodNotAllowed)
		})
	}

	r.Route("/api/v1", func(r chi.Router) {
		// --- Public: no chain ------------------------------------------------
		r.Get("/healthcheck", d.System.Health)
		r.Get("/settings/public", d.System.PublicSettings)
		r.Get("/setup/status", d.Auth.SetupStatus)
		r.Post("/setup", d.Auth.Setup)
		r.With(rl.LoginMiddleware()).Post("/auth/login", d.Auth.Login)
		r.With(rl.RefreshMiddleware()).Post("/auth/refresh", d.Auth.RefreshToken)

		// --- Chain 2: /komga/api/v{1,2}/** — HTTP Basic
		// --- Chain 3: /api/koreader/**, /api/kobo/** — device auth
		// Deferred; see api-structure.md §11.3.

		// --- Chain 4: /api/v1/media/** — scoped cover token or Bearer --------
		//
		// Declared before chain 8 because an <img> cannot send a header: the
		// token arrives as a query parameter, bound to this book and expiring
		// in minutes. Caching headers are disabled on this group.
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireCoverToken(d.Signer, d.UserLoader, bookIDParam))
			r.Get("/media/book/{id}/cover", d.Books.Cover)
		})

		// --- Chain 5: /api/v1/custom-fonts/*/file    — query-param token
		// --- Chain 6: /api/v1/epub/*/file/**         — query-param token
		// --- Chain 7: /api/v1/audiobooks/*/stream/** — query-param token
		// Deferred; see api-structure.md §11.3.

		// --- Chain 8: Bearer JWT --------------------------------------------
		r.Group(func(r chi.Router) {
			r.Use(middleware.RequireAuth(d.Signer, d.UserLoader))
			if d.Settings != nil {
				r.Use(middleware.PageDefaults(d.Settings))
			}

			r.Post("/auth/logout", d.Auth.Logout)
			r.Get("/auth/me", d.Auth.Me)

			// Settings. Reading the whole resource exposes the deployment's
			// content roots and safe-mode state, so it is administrator-only
			// even though the public subset above needs no authentication.
			r.With(middleware.RequireAdmin).Get("/settings", d.System.Get)
			r.With(middleware.RequireAdmin).Put("/settings", d.System.Update)

			// Users. Reading and editing your own account needs no
			// administrator flag; the handler distinguishes self from other,
			// so the route cannot simply be wrapped in RequireAdmin.
			r.Route("/users", func(r chi.Router) {
				r.With(middleware.RequireAdmin).Get("/", d.Users.List)
				r.With(middleware.RequireAdmin).Post("/", d.Users.Create)
				r.Get("/{id}", d.Users.Get)
				r.Put("/{id}", d.Users.Update)
				r.Put("/{id}/password", d.Users.ChangePassword)
				r.With(middleware.RequireAdmin).Delete("/{id}", d.Users.Delete)
			})

			// Libraries.
			manageLibrary := middleware.RequirePermission(domain.PermManageLibrary)
			r.Route("/libraries", func(r chi.Router) {
				r.Get("/", d.Libraries.List)
				r.With(manageLibrary).Post("/", d.Libraries.Create)
				r.Get("/{id}", d.Libraries.Get)
				r.With(manageLibrary).Put("/{id}", d.Libraries.Update)
				r.With(manageLibrary).Delete("/{id}", d.Libraries.Delete)
				r.Get("/{id}/health", d.Libraries.Health)
				r.With(manageLibrary).Post("/{id}/scan", d.Scan.Start)
				// Duplicate review: the handler applies admin-or-manager plus
				// assignment itself (FR-033), so no route-level gate here.
				if d.Duplicates != nil {
					r.Get("/{id}/duplicates", d.Duplicates.List)
					r.Post("/{id}/duplicates/hide", d.Duplicates.Hide)
					r.Post("/{id}/duplicates/unhide", d.Duplicates.Unhide)
					r.Post("/{id}/duplicates/dismiss", d.Duplicates.Dismiss)
					r.Post("/{id}/duplicates/undismiss", d.Duplicates.Undismiss)
				}
			})
			r.With(manageLibrary).Get("/filesystem/browse", d.Libraries.BrowseDirectories)

			// Books.
			download := middleware.RequirePermission(domain.PermDownload)
			// M2 metadata permissions (DEC-076): single-book edit, candidates
			// and cover actions need CAN_EDIT_METADATA; bulk edit needs
			// CAN_BULK_EDIT; refresh, summary and proposals need
			// CAN_BULK_METADATA_REFRESH; provider status is admin-only.
			editMetadata := middleware.RequirePermission(domain.PermEditMetadata)
			bulkEdit := middleware.RequirePermission(domain.PermBulkEdit)
			bulkRefresh := middleware.RequirePermission(domain.PermBulkMetadataRefresh)
			r.Route("/books", func(r chi.Router) {
				// Static route declared before every /{id} route: chi prefers
				// the static segment "metadata" over {id}, and declaring it
				// first keeps that intent visible (router_metadata_test.go).
				r.With(bulkEdit).Post("/metadata/bulk-edit", d.BulkEdit.Edit)

				r.Get("/", d.Books.List)
				r.Get("/{id}", d.Books.Get)
				r.Get("/{id}/cover-token", d.Books.CoverToken)
				// Visible keeper only; any user who can see it (FR-030).
				r.Get("/{id}/copies", d.Books.Copies)
				// Database-only (A22); the handler decides permission by the
				// hidden copy's library (FR-033), so no route-level gate.
				if d.Duplicates != nil {
					r.Post("/{id}/keeper", d.Duplicates.SetKeeper)
				}
				// Database-only write: deliberately not gated by READ_ONLY_STORAGE (A22).
				r.Put("/{id}/read-status", d.Books.SetReadStatus)
				r.With(download).Get("/{id}/download", d.Books.Download)
				r.With(download).Get("/{id}/files/{fileId}/download", d.Books.DownloadFile)
				r.With(middleware.RequirePermission(domain.PermDeleteBook)).
					Delete("/{id}", d.Books.Delete)

				// M2 single-book metadata and covers. Database and DATA_DIR
				// writes only: none is gated by READ_ONLY_STORAGE (DEC-063).
				r.With(editMetadata).Put("/{id}/metadata", d.Metadata.Update)
				r.With(editMetadata).Post("/{id}/metadata/candidates", d.Metadata.Candidates)
				r.With(editMetadata).Post("/{id}/cover", d.MetadataCover.Upload)
				r.With(editMetadata).Post("/{id}/cover/fetch", d.MetadataCover.Fetch)
				r.With(editMetadata).Post("/{id}/cover/generate", d.MetadataCover.Generate)
			})

			// M2 metadata runs, review queue and provider status.
			r.Route("/metadata", func(r chi.Router) {
				r.With(bulkRefresh).Post("/refresh", d.Enrich.Refresh)
				r.With(bulkRefresh).Get("/refresh/{taskId}/summary", d.Enrich.Summary)
				r.With(bulkRefresh).Get("/proposals", d.Proposals.List)
				r.With(bulkRefresh).Post("/proposals/apply", d.Proposals.Apply)
				r.With(bulkRefresh).Post("/proposals/reject", d.Proposals.Reject)
				r.With(bulkRefresh).Get("/proposals/{id}", d.Proposals.Get)
				r.With(middleware.RequireAdmin).Get("/providers", d.Providers.Status)
			})

			// Authors, series, search.
			r.Get("/authors", d.Catalog.Authors)
			r.Get("/authors/{id}", d.Catalog.Author)
			r.Get("/authors/{id}/books", d.Catalog.AuthorBooks)
			r.Get("/series", d.Catalog.Series)
			r.Get("/series/{id}", d.Catalog.SeriesByName)
			r.Get("/series/{id}/books", d.Catalog.SeriesBooks)
			r.Get("/search", d.Catalog.Search)

			// Tasks. Watching a scan you started needs no special capability;
			// cancelling someone's job does.
			r.Get("/tasks", d.Tasks.List)
			r.Get("/tasks/{id}", d.Tasks.Get)
			r.With(middleware.RequirePermission(domain.PermManageTasks)).
				Delete("/tasks/{id}", d.Tasks.Cancel)

			// Audit trail: administrators only.
			if d.AuditLogs != nil {
				r.With(middleware.RequireAdmin).Get("/audit-logs", d.AuditLogs.List)
				r.With(middleware.RequireAdmin).Post("/audit-logs/verify", d.AuditLogs.Verify)
			}
		})

		// Any unmatched /api path is a 404 in the API's own error shape rather
		// than falling through to the SPA, which would return HTML to a client
		// expecting JSON.
		r.NotFound(func(w http.ResponseWriter, r *http.Request) {
			httpx.WriteError(w, r, httpx.NewError(httpx.ErrEndpointNotFound, "No such endpoint"))
		})
	})

	// --- Chain 9: static SPA assets, permit all ------------------------------
	// Unmatched paths resolve to the client's entry document so client-side
	// routing works (input.md §4, LANGUAGE AND RUNTIME).
	//
	// An /api path outside /api/v1 (/api/v2/opds is reserved, not mounted)
	// gets the same JSON 404 as one inside it, never the SPA's HTML.
	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/api" || strings.HasPrefix(req.URL.Path, "/api/"):
			httpx.WriteError(w, req, httpx.NewError(httpx.ErrEndpointNotFound, "No such endpoint"))
		case d.SPA != nil:
			d.SPA.ServeHTTP(w, req)
		default:
			http.NotFound(w, req)
		}
	})

	return r
}

// bookIDParam is the resource a cover token must be scoped to.
func bookIDParam(r *http.Request) string { return chi.URLParam(r, "id") }
