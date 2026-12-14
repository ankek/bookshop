package api_test

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// goldenRawHeaders are the response headers a raw golden pins, in the order
// they are written. Anything else (Date, Content-Length, Set-Cookie, ...) is
// either volatile or not part of the OPDS wire contract.
var goldenRawHeaders = []string{"Content-Type", "WWW-Authenticate", "Retry-After", "Allow"}

var (
	// <updated>, <published> and similar feed timestamps change every run.
	rawElementTimestamp = regexp.MustCompile(`<(updated|published|dcterms:created|dc:date)>[^<]*</(updated|published|dcterms:created|dc:date)>`)
	// created="..." / createdAt="..." style attributes.
	rawAttrTimestamp = regexp.MustCompile(`(created[A-Za-z]*=")[^"]*(")`)
	// A weak validator embeds a content hash that moves with the fixture bytes.
	rawWeakETag = regexp.MustCompile(`W/"[^"]*"`)
)

// assertGoldenRaw compares a raw (non-JSON) response against
// testdata/golden/opds/<name>.<ext>. The file holds the status line, the
// selected headers, a blank line, then the body, so a regression in
// WWW-Authenticate or Retry-After shows up in the same diff as the XML.
//
// It shares the -update flag with assertGolden. Volatile values (feed
// timestamps, weak ETags) are replaced by placeholders, the way
// normalizeVolatile does for JSON, so the key or element still has to be
// present.
func assertGoldenRaw(t *testing.T, name, ext string, status int, body []byte, headers http.Header) {
	t.Helper()
	path := filepath.Join("testdata", "golden", "opds", name+"."+ext)
	if err := checkGoldenRaw(path, status, body, headers, *updateGolden); err != nil {
		t.Errorf("%v", err)
	}
}

// checkGoldenRaw is assertGoldenRaw without the testing plumbing, so the
// helper itself can be tested against a temporary golden.
func checkGoldenRaw(path string, status int, body []byte, headers http.Header, update bool) error {
	got := renderGoldenRaw(status, body, headers)

	if update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return os.WriteFile(path, got, 0o644)
	}

	want, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading golden file: %w\nRegenerate with: go test ./internal/api/ -run TestGolden -update", err)
	}
	if !bytes.Equal(got, want) {
		return fmt.Errorf("wire shape changed for %s.\n--- want ---\n%s\n--- got ---\n%s\n"+
			"If this change is intended, regenerate with -update and review the diff.",
			path, want, got)
	}
	return nil
}

func renderGoldenRaw(status int, body []byte, headers http.Header) []byte {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%d %s\n", status, http.StatusText(status))
	for _, h := range goldenRawHeaders {
		for _, v := range headers.Values(h) {
			fmt.Fprintf(&buf, "%s: %s\n", h, normalizeRaw(v))
		}
	}
	buf.WriteString("\n")
	buf.WriteString(normalizeRaw(string(body)))
	return buf.Bytes()
}

// normalizeRaw replaces run-dependent text with a placeholder.
func normalizeRaw(s string) string {
	s = rawElementTimestamp.ReplaceAllStringFunc(s, func(m string) string {
		tag := m[1:strings.IndexByte(m, '>')]
		return "<" + tag + ">&lt;" + tag + "&gt;</" + tag + ">"
	})
	s = rawAttrTimestamp.ReplaceAllString(s, `${1}<created>${2}`)
	return rawWeakETag.ReplaceAllString(s, `W/"<etag>"`)
}

func TestAssertGoldenRaw(t *testing.T) {
	headers := http.Header{}
	headers.Set("Content-Type", "application/atom+xml;profile=opds-catalog")
	headers.Set("WWW-Authenticate", `Basic realm="BookShop OPDS"`)
	headers.Set("Date", "Mon, 01 Jan 2024 00:00:00 GMT")
	body := func(updated, etag string) []byte {
		return []byte(`<feed><updated>` + updated + `</updated><link created="` + updated +
			`" etag='W/"` + etag + `"'/></feed>`)
	}
	path := filepath.Join(t.TempDir(), "opds", "self.xml")

	t.Run("update writes status, selected headers, blank line, body", func(t *testing.T) {
		if err := checkGoldenRaw(path, 401, body("2024-01-01T00:00:00Z", "abc"), headers, true); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		s := string(got)
		for _, want := range []string{
			"401 Unauthorized\n",
			"Content-Type: application/atom+xml;profile=opds-catalog\n",
			`WWW-Authenticate: Basic realm="BookShop OPDS"` + "\n\n<feed>",
			"<updated>&lt;updated&gt;</updated>",
			`created="<created>"`,
			`W/"<etag>"`,
		} {
			if !strings.Contains(s, want) {
				t.Errorf("golden lacks %q:\n%s", want, s)
			}
		}
		if strings.Contains(s, "Date:") || strings.Contains(s, "2024-01-01") || strings.Contains(s, "abc") {
			t.Errorf("volatile or unselected value leaked into golden:\n%s", s)
		}
	})

	t.Run("volatile values do not cause a diff", func(t *testing.T) {
		if err := checkGoldenRaw(path, 401, body("2031-12-31T23:59:59Z", "zzz"), headers, false); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("status change is reported with both documents", func(t *testing.T) {
		err := checkGoldenRaw(path, 403, body("2024-01-01T00:00:00Z", "abc"), headers, false)
		if err == nil || !strings.Contains(err.Error(), "--- want ---") ||
			!strings.Contains(err.Error(), "403 Forbidden") || !strings.Contains(err.Error(), "401 Unauthorized") {
			t.Fatalf("want a want/got diff, got %v", err)
		}
	})

	t.Run("header change is detected", func(t *testing.T) {
		h := headers.Clone()
		h.Set("Retry-After", "30")
		if err := checkGoldenRaw(path, 401, body("2024-01-01T00:00:00Z", "abc"), h, false); err == nil {
			t.Fatal("added Retry-After header went unnoticed")
		}
	})

	t.Run("body change is detected", func(t *testing.T) {
		if err := checkGoldenRaw(path, 401, []byte("<feed/>"), headers, false); err == nil {
			t.Fatal("body change went unnoticed")
		}
	})

	t.Run("missing golden explains how to regenerate", func(t *testing.T) {
		err := checkGoldenRaw(filepath.Join(t.TempDir(), "absent.xml"), 200, nil, headers, false)
		if err == nil || !strings.Contains(err.Error(), "-update") {
			t.Fatalf("want regenerate hint, got %v", err)
		}
	})
}
