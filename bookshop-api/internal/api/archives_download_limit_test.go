package api_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// dlSlots is the size of the shared inflate semaphore (NFR-004, A-series:
// a buffered channel of 8, a code constant).
const dlSlots = 8

// dlHoldSize is big enough that an unread body cannot fit in the socket buffers
// (the client receive buffer is 4 KiB), small enough to keep the -race build of
// the fixture quick.
const dlHoldSize = 10 << 20

// dlHold starts n deflated downloads of path on srv and keeps each in flight
// (headers and one byte read, the rest left unread so the server's write
// blocks) until the returned cancel for it is called. It returns once every
// stream has begun. A stream that is refused is a test failure: the first
// dlSlots must all be admitted.
func dlHold(t *testing.T, e *dlEnv, srv *httptest.Server, c *http.Client, n int, path string) []context.CancelFunc {
	t.Helper()
	cancels := make([]context.CancelFunc, n)
	var wg sync.WaitGroup
	errs := make(chan error, n)
	t.Cleanup(wg.Wait) // registered first, so it runs after the cancels below
	for i := range n {
		ctx, cancel := context.WithCancel(context.Background())
		cancels[i] = cancel
		t.Cleanup(cancel)
		wg.Go(func() {
			resp, err := e.dlLiveGet(ctx, c, srv, http.MethodGet, path, false)
			if err != nil {
				errs <- err
				return
			}
			if resp.StatusCode != http.StatusOK {
				errs <- fmt.Errorf("held stream status = %d, want 200", resp.StatusCode)
				resp.Body.Close()
				return
			}
			var one [1]byte
			if _, err := io.ReadFull(resp.Body, one[:]); err != nil {
				errs <- err
				resp.Body.Close()
				return
			}
			errs <- nil
			<-ctx.Done() // held: unread, open
			resp.Body.Close()
		})
	}
	for i := range n {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("holding stream %d of %d: %v", i+1, n, err)
			}
		case <-time.After(60 * time.Second):
			t.Fatalf("only %d of %d streams began in time", i, n)
		}
	}
	return cancels
}

// dlLimitLayout is the fixture of the semaphore and HEAD tests: one big
// deflated entry to hold slots with, a small deflated and a small stored one to
// probe with, and a loose file.
func dlLimitLayout(t *testing.T) (*dlLayout, []byte, []byte) {
	t.Helper()
	small := dlEPUB(t, "Small Deflated", 32, 64<<10)
	stored := dlEPUB(t, "Small Stored", 33, 64<<10)
	l := newDlLayout().
		add("hold.zip", "hold.epub", archivetest.Deflate, dlEPUB(t, "Held", 31, dlHoldSize)).
		add("probe.zip", "small-deflated.epub", archivetest.Deflate, small).
		add("probe.zip", "small-stored.epub", archivetest.Store, stored)
	return l, small, stored
}

// TestArchiveDownloadSemaphore (NFR-004, FR-025, SC-010): with 8 deflated
// streams in flight the 9th gets 503 SERVICE_UNAVAILABLE + Retry-After: 2
// (REST: the error-service-unavailable.json body; OPDS: opds-503.txt), a
// stored entry and a loose file still succeed, and a slot is free again after a
// stream ends.
func TestArchiveDownloadSemaphore(t *testing.T) {
	l, small, stored := dlLimitLayout(t)
	e := newDlEnv(t, l, map[string]string{"Loose.pdf": "%PDF-1.4 the loose book"})
	srv, client := e.dlLive(true)

	hold := e.row("hold.zip", "hold.epub")
	deflated := e.row("probe.zip", "small-deflated.epub")
	storedRow := e.row("probe.zip", "small-stored.epub")
	loose := e.looseRow("Loose.pdf")

	cancels := dlHold(t, e, srv, client, dlSlots, dlFilePath(hold))

	t.Run("9th-rest-is-503", func(t *testing.T) {
		for _, path := range []string{dlPrimaryPath(deflated), dlFilePath(deflated)} {
			resp, err := e.dlLiveGet(context.Background(), client, srv, http.MethodGet, path, false)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Errorf("%s with %d streams in flight = %d, want 503", path, dlSlots, resp.StatusCode)
				continue
			}
			if got := resp.Header.Get("Retry-After"); got != "2" {
				t.Errorf("%s Retry-After = %q, want 2", path, got)
			}
			if ct, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); ct != "application/json" {
				t.Errorf("%s Content-Type = %q, want JSON", path, ct)
			}
			requireErrorGolden(t, "error-service-unavailable", path, body)
		}
	})

	t.Run("9th-opds-is-503", func(t *testing.T) {
		resp, err := e.dlLiveGet(context.Background(), client, srv, http.MethodGet, dlOPDSPath(deflated), true)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("OPDS with %d streams in flight = %d, want 503", dlSlots, resp.StatusCode)
		}
		assertGoldenRaw(t, "opds-503", "txt", resp.StatusCode, body, resp.Header)
	})

	t.Run("stored-entry-still-served", func(t *testing.T) {
		for _, rt := range dlRoutes {
			resp, err := e.dlLiveGet(context.Background(), client, srv, http.MethodGet, rt.path(storedRow), rt.opds)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !bytes.Equal(body, stored) {
				t.Errorf("stored entry on %s = %d (%d bytes), want 200 with the entry (stored streams take no slot)",
					rt.name, resp.StatusCode, len(body))
			}
		}
	})

	t.Run("loose-file-still-served", func(t *testing.T) {
		resp, err := e.dlLiveGet(context.Background(), client, srv, http.MethodGet, dlFilePath(loose), false)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != "%PDF-1.4 the loose book" {
			t.Errorf("loose file = %d %q, want 200 with the file", resp.StatusCode, body)
		}
	})

	t.Run("slot-free-after-a-stream-ends", func(t *testing.T) {
		cancels[0]() // the client goes away; the server's blocked write fails and releases the slot
		deadline := time.Now().Add(10 * time.Second)
		var last int
		for time.Now().Before(deadline) {
			resp, err := e.dlLiveGet(context.Background(), client, srv, http.MethodGet, dlFilePath(deflated), false)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			last = resp.StatusCode
			if last == http.StatusOK {
				if !bytes.Equal(body, small) {
					t.Errorf("deflated entry after the slot freed: %d bytes, want the entry's %d", len(body), len(small))
				}
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Errorf("no slot became free after a held stream ended (last status %d, want 200)", last)
	})
}

// TestArchiveDownloadHead (FR-021, A16; only meaningful where the router
// serves HEAD, which is the OPDS acquisition route): a HEAD answers headers
// only with the declared size, never inflates (a damaged entry still answers
// 200) and never takes a semaphore slot (HEADs with the slots otherwise full
// leave the last slot usable). REST downloads are GET-only: a HEAD there must
// not return a body.
func TestArchiveDownloadHead(t *testing.T) {
	l, small, _ := dlLimitLayout(t)
	damaged := dlEPUB(t, "Damaged", 34, 1<<20)
	l.add("damaged.zip", "damaged.epub", archivetest.Deflate, damaged)
	e := newDlEnv(t, l, nil)
	srv, client := e.dlLive(true)

	hold := e.row("hold.zip", "hold.epub")
	deflated := e.row("probe.zip", "small-deflated.epub")
	dmg := e.row("damaged.zip", "damaged.epub")
	dlCorrupt(t, filepath.Join(e.root, "damaged.zip"), "damaged.epub", false)

	cancels := dlHold(t, e, srv, client, dlSlots-1, dlFilePath(hold))
	_ = cancels

	head := func(path string, opds bool) (*http.Response, []byte) {
		resp, err := e.dlLiveGet(context.Background(), client, srv, http.MethodHead, path, opds)
		if err != nil {
			t.Fatalf("HEAD %s: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, body
	}

	t.Run("opds-head-is-header-only", func(t *testing.T) {
		for i := range dlSlots + 4 { // more HEADs than slots: none may hold one
			resp, body := head(dlOPDSPath(deflated), true)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("HEAD %d = %d, want 200 (a HEAD never takes a slot)", i, resp.StatusCode)
			}
			if len(body) != 0 {
				t.Errorf("HEAD returned %d body bytes", len(body))
			}
			if got := resp.Header.Get("Content-Length"); got != strconv.Itoa(len(small)) {
				t.Errorf("HEAD Content-Length = %q, want the declared entry size %d", got, len(small))
			}
		}
	})

	t.Run("opds-head-does-not-inflate", func(t *testing.T) {
		resp, _ := head(dlOPDSPath(dmg), true)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Length") != strconv.Itoa(len(damaged)) {
			t.Errorf("HEAD of a damaged deflated entry = %d, Content-Length %q, want 200 and %d (headers come from the central directory, nothing is inflated)",
				resp.StatusCode, resp.Header.Get("Content-Length"), len(damaged))
		}
	})

	t.Run("rest-head-has-no-body", func(t *testing.T) {
		resp, body := head(dlFilePath(deflated), false)
		if resp.StatusCode == http.StatusOK && len(body) != 0 {
			t.Errorf("HEAD on a REST download returned %d body bytes", len(body))
		}
		if resp.StatusCode == http.StatusOK && resp.Header.Get("Content-Length") != strconv.Itoa(len(small)) {
			t.Errorf("HEAD 200 Content-Length = %q, want %d", resp.Header.Get("Content-Length"), len(small))
		}
	})

	t.Run("last-slot-still-free", func(t *testing.T) {
		resp, err := e.dlLiveGet(context.Background(), client, srv, http.MethodGet, dlFilePath(deflated), false)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || !bytes.Equal(body, small) {
			t.Errorf("GET with %d of %d slots held and %d HEADs = %d (%d bytes), want 200 with the entry",
				dlSlots-1, dlSlots, dlSlots+4, resp.StatusCode, len(body))
		}
	})
}
