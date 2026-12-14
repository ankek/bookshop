package jobs_test

// T006 (TDD red): crash/restart durability of a library scan.
//
// A child server process starts a scan over 2,000 files and is SIGKILLed
// mid-run. A second child starts against the same database; the startup
// reconciler plus the queue must resume the task and finish it (A19: retry up
// to 3 attempts after process death). Afterwards the catalog must be exact and
// a new scan must be accepted.

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/jobs"
	"github.com/bookshop-app/bookshop/internal/store/postgres"
)

const (
	crashFileCount   = 2000
	crashPhaseWait   = 120 * time.Second // each wait: processed>0, then COMPLETED
	crashPollEvery   = 100 * time.Millisecond
	crashChildOutCap = 16 << 10
)

// syncBuf is a goroutine-safe stderr capture.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.b.String()
	if len(out) > crashChildOutCap {
		out = "..." + out[len(out)-crashChildOutCap:]
	}
	return out
}

type crashChild struct {
	cmd    *exec.Cmd
	done   chan struct{} // closed when the process has exited
	stderr *syncBuf
}

// startCrashChild re-executes the test binary as a server process.
func startCrashChild(t *testing.T, libID int64, root string, submit bool) *crashChild {
	t.Helper()

	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashChild$", "-test.v", "-test.timeout=15m")
	cmd.Env = append(os.Environ(),
		envChild+"=1",
		envSubmit+"="+boolStr(submit),
		envLibraryID+"="+strconv.FormatInt(libID, 10),
		envRoot+"="+root,
	)
	c := &crashChild{cmd: cmd, done: make(chan struct{}), stderr: &syncBuf{}}
	cmd.Stderr = c.stderr
	cmd.Stdout = c.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	go func() {
		_ = cmd.Wait()
		close(c.done)
	}()
	t.Cleanup(func() { // never leave an orphan behind
		_ = cmd.Process.Kill()
		<-c.done
	})
	return c
}

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// exited reports whether the child process has already died.
func (c *crashChild) exited() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func epubBytes(title string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, body string) {
		w, _ := zw.Create(name)
		_, _ = w.Write([]byte(body))
	}
	add("mimetype", "application/epub+zip")
	add("META-INF/container.xml", `<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="content.opf"/></rootfiles>
</container>`)
	add("content.opf", `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>`+title+`</dc:title>
    <dc:creator>Crash Author</dc:creator>
    <dc:language>en</dc:language>
  </metadata>
  <manifest/>
</package>`)
	_ = zw.Close()
	return buf.Bytes()
}

func TestCrashRestartResumesScan(t *testing.T) {
	if testing.Short() {
		t.Skip("crash/restart test generates 2,000 files and runs for a while")
	}
	pool := postgres.TestPool(t) // skips when TEST_DATABASE_URL is unset
	ctx := context.Background()

	// Given a library of 2,000 minimal valid EPUBs, one book per file.
	root := t.TempDir()
	for i := range crashFileCount {
		dir := filepath.Join(root, fmt.Sprintf("d%02d", i/100))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("book-%04d.epub", i)
		if err := os.WriteFile(filepath.Join(dir, name),
			epubBytes(fmt.Sprintf("Crash Book %04d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	libID, err := postgres.NewLibraryStore(pool).Create(ctx, postgres.CreateLibraryParams{
		Name:             "Crash",
		Paths:            []string{"."},
		OrganizationMode: domain.ModeBookPerFile,
		AllowedFormats:   []domain.FileType{domain.FileTypeEPUB},
		FormatPriority:   []domain.FileType{domain.FileTypeEPUB},
	})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}

	scanState := func() (status string, processed int64, attempt int, ok bool) {
		err := pool.QueryRow(ctx,
			`SELECT status, processed, attempt FROM tasks
			 WHERE type = 'LIBRARY_SCAN' AND library_id = $1
			 ORDER BY started_at DESC LIMIT 1`, libID).Scan(&status, &processed, &attempt)
		return status, processed, attempt, err == nil
	}
	waitFor := func(what string, child *crashChild, cond func(status string, processed int64) bool) {
		t.Helper()
		deadline := time.Now().Add(crashPhaseWait)
		for time.Now().Before(deadline) {
			if status, processed, _, ok := scanState(); ok && cond(status, processed) {
				return
			}
			if child.exited() {
				// One last look: the child may have finished the work and gone.
				if status, processed, _, ok := scanState(); ok && cond(status, processed) {
					return
				}
				t.Fatalf("child exited while waiting for %s; child output:\n%s", what, child.stderr.String())
			}
			time.Sleep(crashPollEvery)
		}
		status, processed, attempt, _ := scanState()
		t.Fatalf("timed out after %s waiting for %s (status=%s processed=%d attempt=%d); child output:\n%s",
			crashPhaseWait, what, status, processed, attempt, child.stderr.String())
	}

	// When the first server process starts the scan and is killed mid-run.
	first := startCrashChild(t, libID, root, true)
	waitFor("scan progress (processed>0)", first, func(_ string, processed int64) bool { return processed > 0 })
	if status, _, _, _ := scanState(); status == string(domain.TaskCompleted) {
		t.Fatal("scan completed before it could be killed; fixture too small for this machine")
	}
	if err := first.cmd.Process.Kill(); err != nil { // SIGKILL: no graceful shutdown
		t.Fatalf("SIGKILL first child: %v", err)
	}
	<-first.done

	// And a second server process starts against the same database.
	second := startCrashChild(t, libID, root, false)
	waitFor("task COMPLETED after restart", second, func(status string, _ int64) bool {
		return status == string(domain.TaskCompleted)
	})

	// Then the task was retried, and the catalog is exact.
	status, _, attempt, _ := scanState()
	if status != string(domain.TaskCompleted) {
		t.Errorf("status = %s, want COMPLETED", status)
	}
	if attempt < 2 {
		t.Errorf("attempt = %d, want >= 2 (the killed run counts as attempt 1)", attempt)
	}

	var books int64
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM books WHERE library_id = $1 AND NOT deleted`, libID).Scan(&books); err != nil {
		t.Fatal(err)
	}
	if books != crashFileCount {
		t.Errorf("books = %d, want %d", books, crashFileCount)
	}

	var dupes int64
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM (
			SELECT file_sub_path FROM book_files
			GROUP BY file_sub_path HAVING count(*) > 1) d`).Scan(&dupes); err != nil {
		t.Fatal(err)
	}
	if dupes != 0 {
		t.Errorf("duplicate book_files.file_sub_path groups = %d, want 0", dupes)
	}

	var files int64
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM book_files WHERE file_sub_path LIKE '%.epub'`).Scan(&files); err != nil {
		t.Fatal(err)
	}
	if files != crashFileCount {
		t.Errorf("book_files = %d, want %d", files, crashFileCount)
	}

	// And a new scan is accepted afterwards (the active-run slot was released).
	if err := second.cmd.Process.Kill(); err != nil {
		t.Fatalf("kill second child: %v", err)
	}
	<-second.done

	svc, err := newCrashService(pool, root)
	if err != nil {
		t.Fatalf("build service: %v", err)
	}
	startCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := svc.Start(startCtx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		sctx, c := context.WithTimeout(context.Background(), 30*time.Second)
		defer c()
		_ = svc.Shutdown(sctx)
	})
	if _, err := svc.Submit(startCtx, domain.TaskTypeLibraryScan, &libID,
		jobs.ScanArgs{V: jobs.ScanArgsVersion, LibraryID: libID}); err != nil {
		if strings.Contains(err.Error(), jobs.ErrAlreadyRunning.Error()) {
			t.Fatalf("new scan rejected with 409 after completion: %v", err)
		}
		t.Fatalf("new scan not accepted: %v", err)
	}
}
