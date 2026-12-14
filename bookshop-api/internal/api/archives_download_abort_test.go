package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/archive/archivetest"
)

// dlLogCapture is a slog handler that keeps every record.
type dlLogCapture struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (c *dlLogCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *dlLogCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.recs = append(c.recs, r.Clone())
	return nil
}
func (c *dlLogCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *dlLogCapture) WithGroup(string) slog.Handler      { return c }

// warnsMentioning returns the WARN-or-worse records whose message or
// attributes mention needle.
func (c *dlLogCapture) warnsMentioning(needle string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, r := range c.recs {
		if r.Level < slog.LevelWarn {
			continue
		}
		text := r.Message
		r.Attrs(func(a slog.Attr) bool { text += " " + a.Key + "=" + a.Value.String(); return true })
		if bytes.Contains([]byte(text), []byte(needle)) {
			out = append(out, text)
		}
	}
	return out
}

// dlCorrupt flips bytes inside one deflated entry's compressed data on disk,
// leaving the central directory (and so the (size, CRC) fingerprint) intact.
// tail picks the last bytes of the compressed stream instead of the middle.
func dlCorrupt(t *testing.T, path, entry string, tail bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range zr.File {
		if f.Name != entry {
			continue
		}
		off, err := f.DataOffset()
		if err != nil {
			t.Fatal(err)
		}
		start := off + int64(f.CompressedSize64)/2
		if tail {
			start = off + int64(f.CompressedSize64) - 6
		}
		for i := range int64(4) {
			data[start+i] ^= 0xA5
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("%s not found in %s", entry, path)
}

// TestArchiveDownloadCRCAbort (FR-024, R-7): a deflated entry whose bytes
// were damaged after the scan ends with a short or reset body (the client sees
// an error, never a complete corrupt file) and logs a WARN. Stored entries
// have no CRC at stream time and are out of scope here (contracts/wire.md).
func TestArchiveDownloadCRCAbort(t *testing.T) {
	midBody := dlEPUB(t, "Corrupt Middle", 21, 4<<20)
	tailBody := dlEPUB(t, "Corrupt Tail", 22, 4<<20)
	l := newDlLayout().
		add("corrupt-mid.zip", "mid.epub", archivetest.Deflate, midBody).
		add("corrupt-tail.zip", "tail.epub", archivetest.Deflate, tailBody)
	e := newDlEnv(t, l, nil)

	// A healthy control proves the entries are downloadable before the damage.
	srv, client := e.dlLive(false)
	for _, f := range l.fx {
		resp, err := e.dlLiveGet(context.Background(), client, srv, http.MethodGet, dlFilePath(e.row(f.Zip, f.Entry)), false)
		if err != nil {
			t.Fatalf("%s before the damage: %v", f.Entry, err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil || !bytes.Equal(body, f.Body) {
			t.Errorf("%s before the damage = %d, err=%v, %d bytes (want 200 and the entry's %d bytes)",
				f.Entry, resp.StatusCode, err, len(body), len(f.Body))
		}
	}

	dlCorrupt(t, filepath.Join(e.root, "corrupt-mid.zip"), "mid.epub", false)
	dlCorrupt(t, filepath.Join(e.root, "corrupt-tail.zip"), "tail.epub", true)

	logs := &dlLogCapture{}
	prev := slog.Default()
	slog.SetDefault(slog.New(logs))
	t.Cleanup(func() { slog.SetDefault(prev) })

	for _, f := range l.fx {
		for _, rt := range []dlRoute{dlRoutes[1], dlRoutes[2]} {
			t.Run(f.Entry+"/"+rt.name, func(t *testing.T) {
				resp, err := e.dlLiveGet(context.Background(), client, srv, http.MethodGet, rt.path(e.row(f.Zip, f.Entry)), rt.opds)
				if err != nil {
					return // reset before the headers: the client saw an error
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("status = %d, want the transfer to start (200) and then abort: %.120s", resp.StatusCode, body)
				}
				if err == nil {
					t.Errorf("the client read %d bytes to a clean end (Content-Length %d): a damaged entry must end short or reset",
						len(body), resp.ContentLength)
				}
				if bytes.Equal(body, f.Body) {
					t.Errorf("the damaged entry came back whole")
				}
			})
		}
	}
	// The WARN is logged by the request goroutine before the abort; give the
	// server a moment to finish unwinding the last request.
	deadline := time.Now().Add(2 * time.Second)
	for len(logs.warnsMentioning("mid.epub")) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	for _, f := range l.fx {
		if len(logs.warnsMentioning(f.Entry)) == 0 {
			t.Errorf("no WARN record mentions %s (path, entry and reason are logged, R-7)", f.Entry)
		}
	}
}
