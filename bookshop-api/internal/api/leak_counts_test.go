package api_test

// T019: counts: the libraries list and resource, and library health. Every
// count drops by exactly the hidden number (CHK405), except fileCount, which
// keeps the hidden files (FR-036).

import (
	"net/http"
	"strconv"
	"testing"
)

func (w *leakWorld) checkCounts(t *testing.T) {
	t.Helper()

	t.Run("libraries list", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr", "reader", "other"} {
			var libs []struct {
				ID        int64 `json:"id"`
				BookCount int   `json:"bookCount"`
			}
			w.decodeBody(t, w.expectOK(t, u, "/api/v1/libraries"), &libs)
			got := map[int64]int{}
			for _, l := range libs {
				got[l.ID] = l.BookCount
			}
			wantCounts(t, u+" GET /libraries", got, w.libraryCounts(u))
		}
	})

	t.Run("library resource", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr"} {
			var lib struct {
				BookCount int `json:"bookCount"`
			}
			path := "/api/v1/libraries/" + strconv.FormatInt(w.libA, 10)
			w.decodeBody(t, w.expectOK(t, u, path), &lib)
			if want := len(w.where(u, func(r *leakRow) bool { return r.lib == w.libA })); lib.BookCount != want {
				t.Errorf("%s GET %s bookCount = %d, want %d", u, path, lib.BookCount, want)
			}
		}
	})

	t.Run("library health", func(t *testing.T) {
		for _, u := range []string{"admin", "mgr"} {
			path := "/api/v1/libraries/" + strconv.FormatInt(w.libA, 10) + "/health"
			var h struct {
				BookCount     int            `json:"bookCount"`
				FileCount     int            `json:"fileCount"`
				FilesByFormat map[string]int `json:"filesByFormat"`
				Duplicates    struct {
					HiddenBooks int `json:"hiddenBooks"`
				} `json:"duplicates"`
			}
			w.decodeBody(t, w.expectOK(t, u, path), &h)
			if want := len(w.where(u, func(r *leakRow) bool { return r.lib == w.libA })); h.BookCount != want {
				t.Errorf("%s GET %s bookCount = %d, want %d (hidden copies are not books of the library)", u, path, h.BookCount, want)
			}
			if h.Duplicates.HiddenBooks != len(w.hiddenRows()) {
				t.Errorf("%s GET %s duplicates.hiddenBooks = %d, want %d", u, path, h.Duplicates.HiddenBooks, len(w.hiddenRows()))
			}
			if w.keeperDeleted {
				continue // whether a soft-deleted keeper's file counts is not part of FR-036
			}
			// FR-036: fileCount includes the hidden files (K, V1, V2, C1 and C2 have one each).
			if h.FileCount != 5 {
				t.Errorf("%s GET %s fileCount = %d, want 5 (FR-036: hidden files stay in the file stats)", u, path, h.FileCount)
			}
			wantCounts(t, u+" GET "+path+" filesByFormat", h.FilesByFormat,
				map[string]int{"EPUB": 2, "CBX": 1, "PDF": 1, "FB2": 1})
		}
		// A library the caller was not assigned is no oracle for its counts.
		if rec := w.do("other", http.MethodGet, "/api/v1/libraries/"+strconv.FormatInt(w.libA, 10)+"/health", nil); rec.Code == http.StatusOK {
			t.Errorf("other GET health of library A = 200 %s, want it refused", rec.Body)
		}
	})
}

// TestLeakCountsAndHealth: libraries list counts, the library resource and
// library health.
func TestLeakCountsAndHealth(t *testing.T) {
	w := newLeakWorld(t)
	w.hide()
	w.checkCounts(t)
}
