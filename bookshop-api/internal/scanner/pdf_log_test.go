package scanner

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"
)

// captureAll captures slog output at DEBUG so tests can assert the level of
// each record.
func captureAll(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

// lines returns log lines mentioning name.
func logLinesFor(out, name string) []string {
	var res []string
	for l := range strings.SplitSeq(out, "\n") {
		if strings.Contains(l, name) {
			res = append(res, l)
		}
	}
	return res
}

func scanOnePDF(t *testing.T, name string, data []byte) string {
	t.Helper()
	s, lib, root, _ := newFixture(t)
	robustLib(s, lib)
	logs := captureAll(t)
	putBytes(t, root, name, data)
	if _, err := s.Scan(context.Background(), lib, nil); err != nil {
		t.Fatalf("scan: %v", err)
	}
	return logs.String()
}

// FR-016/SC-005: a truncated PDF is an extraction failure: WARN with type=pdf
// and a reason.
func TestScanLogsTruncatedPDFWarns(t *testing.T) {
	valid := minimalPDFBytes()
	out := scanOnePDF(t, "Truncated.pdf", valid[:100])
	var found bool
	// The scanner logs the domain FileType value, which is upper case.
	for _, l := range logLinesFor(out, "Truncated.pdf") {
		if strings.Contains(l, "level=WARN") && strings.Contains(l, "extraction failed; using fallback") &&
			strings.Contains(l, "type=PDF") && strings.Contains(l, "reason=") {
			found = true
		}
	}
	if !found {
		t.Errorf("want WARN 'extraction failed; using fallback' with type=pdf and reason; logs:\n%s", out)
	}
}

func assertNothingAboveDebug(t *testing.T, out string) {
	t.Helper()
	for l := range strings.SplitSeq(out, "\n") {
		for _, lvl := range []string{"level=INFO", "level=WARN", "level=ERROR"} {
			if strings.Contains(l, lvl) {
				t.Errorf("unexpected %s record: %s", lvl, l)
			}
		}
	}
}

func TestScanLogsMetadataLessPDFQuiet(t *testing.T) {
	assertNothingAboveDebug(t, scanOnePDF(t, "Plain.pdf", minimalPDFBytes()))
}

func TestScanLogsPasswordProtectedPDFQuiet(t *testing.T) {
	assertNothingAboveDebug(t, scanOnePDF(t, "Locked.pdf", passwordPDFBytes(t)))
}

// minimalPDFBytes is a valid single-page PDF with no /Info dictionary.
func minimalPDFBytes() []byte {
	var b bytes.Buffer
	offs := []int{}
	obj := func(s string) { offs = append(offs, b.Len()); b.WriteString(s) }
	b.WriteString("%PDF-1.4\n")
	obj("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	obj("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	obj("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>\nendobj\n")
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 4\n0000000000 65535 f \n")
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", x)
	return b.Bytes()
}

func passwordPDFBytes(t *testing.T) []byte {
	t.Helper()
	dir := t.TempDir()
	in, out := filepath.Join(dir, "in.pdf"), filepath.Join(dir, "locked.pdf")
	if err := os.WriteFile(in, minimalPDFBytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := api.EncryptFile(t.Context(), in, out, model.NewAESConfiguration("userpw", "ownerpw", 256)); err != nil {
		t.Fatalf("encrypting fixture: %v", err)
	}
	return mustRead(t, out)
}
