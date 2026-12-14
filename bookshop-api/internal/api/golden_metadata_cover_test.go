package api_test

import (
	"net/http"
	"testing"
)

// TestGoldenMetadataCover pins the cover action wire shapes (T021, FR-044):
// the success body and the four cover error envelopes. Fetches go through the
// SSRF-guarded test seams, so nothing here touches the network. The
// book-cover-update push frame is pinned by internal/push TestGolden (it needs
// the real hub); here the announcement is only counted.
func TestGoldenMetadataCover(t *testing.T) {
	s, id := newPutFixture(t)
	ev := &coverEvents{}
	s.mdSvc.Events = ev

	n := newCoverNet(map[string][]byte{"ok.example.test": coverTestPNG(t, 12, 18)})
	n.handlers["gone.example.test"] = func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "gone", http.StatusNotFound)
	}
	n.ips["gone.example.test"] = n.ips["ok.example.test"]
	s.mdSvc.Fetcher = n.client()
	s.mdSvc.Providers = newFakeProviders(coverTestPNG(t, 20, 30))

	fetch := coverPath(id, "/fetch")

	rec := s.expect(s.do(http.MethodPost, fetch, map[string]any{"url": "http://ok.example.test/c.png"}), http.StatusOK)
	assertGolden(t, "metadata-cover-ok", rec.Body.Bytes())
	if ev.count() != 1 {
		t.Errorf("book-cover-update announcements = %d, want 1", ev.count())
	}

	rec = s.expect(s.upload(id, "file", "cover.png", []byte("not an image at all")), http.StatusUnprocessableEntity)
	assertGolden(t, "error-cover-invalid-image", rec.Body.Bytes())

	rec = s.expect(s.do(http.MethodPost, fetch, map[string]any{"url": "http://gone.example.test/c.png"}), http.StatusBadGateway)
	assertGolden(t, "error-cover-fetch-failed", rec.Body.Bytes())

	rec = s.expect(s.do(http.MethodPost, fetch, map[string]any{"url": "http://127.0.0.1/c.png"}), http.StatusUnprocessableEntity)
	assertGolden(t, "error-cover-url-forbidden", rec.Body.Bytes())

	rec = s.expect(s.do(http.MethodPost, fetch, map[string]any{"provider": "nosuch", "externalId": "X1"}), http.StatusNotFound)
	assertGolden(t, "error-provider-not-found", rec.Body.Bytes())

	if ev.count() != 1 {
		t.Errorf("failed actions announced a cover update: %d", ev.count())
	}
}
