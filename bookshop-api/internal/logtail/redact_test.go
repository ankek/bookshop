package logtail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/bookshop-app/bookshop/internal/push"
)

const (
	testJWT   = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjMifQ.c2lnbmF0dXJl"
	testDBURL = "postgres://bookshop:hunter2@db:5432/bookshop?sslmode=disable"
)

type capture struct {
	mu    sync.Mutex
	lines []push.LogLine
}

func (c *capture) PublishLog(l push.LogLine) {
	c.mu.Lock()
	c.lines = append(c.lines, l)
	c.mu.Unlock()
}

func newTestLogger() (*slog.Logger, *bytes.Buffer, *Ring, *capture) {
	var buf bytes.Buffer
	ring := NewRing(DefaultCapacity)
	cap := &capture{}
	under := slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	return slog.New(New(under, ring, cap)), &buf, ring, cap
}

func TestRedaction(t *testing.T) {
	lg, buf, ring, cap := newTestLogger()
	lg = lg.With(slog.String("Authorization", "Bearer abcdefghijkl"))
	lg.Info("login "+testDBURL,
		"password", "p@ss",
		"refreshToken", "rt-123",
		"access_token", "at-456",
		"jwt", testJWT,
		"cover_token", "ct-789",
		"DATABASE_URL", testDBURL,
		"url", "/covers/1?token=abc123&w=200",
		slog.Group("req", slog.String("SECRET", "s3"), slog.String("path", "/x")),
		"err", errors.New("dial "+testDBURL),
	)
	snap := ring.Snapshot()
	if len(snap) != 1 || len(cap.lines) != 1 {
		t.Fatalf("ring=%d published=%d", len(snap), len(cap.lines))
	}
	b, _ := json.Marshal(snap[0])
	out := string(b)
	for _, leak := range []string{"p@ss", "rt-123", "at-456", testJWT, "ct-789", "hunter2", "abc123", "abcdefghijkl", `"s3"`} {
		if strings.Contains(out, leak) {
			t.Errorf("leaked %q in %s", leak, out)
		}
	}
	for _, keep := range []string{"/x", "w=200", "postgres://", "@db:5432"} {
		if !strings.Contains(out, keep) {
			t.Errorf("lost %q in %s", keep, out)
		}
	}
	if snap[0].Attrs["password"] != Mask {
		t.Errorf("password not masked: %v", snap[0].Attrs["password"])
	}
	// pass-through to underlying handler is untouched.
	if !strings.Contains(buf.String(), "hunter2") {
		t.Errorf("underlying handler should receive the original record")
	}
}

func TestNegativeControl(t *testing.T) {
	lg, _, ring, _ := newTestLogger()
	lg.Info("imported The Token of Eyjafjallajökull",
		"tokenizer", "wordpiece", "title", "Secret Garden", "pages", 320, "ok", true)
	l := ring.Snapshot()[0]
	if l.Msg != "imported The Token of Eyjafjallajökull" {
		t.Errorf("msg altered: %q", l.Msg)
	}
	if l.Attrs["tokenizer"] != "wordpiece" || l.Attrs["title"] != "Secret Garden" ||
		l.Attrs["pages"] != int64(320) || l.Attrs["ok"] != true {
		t.Errorf("harmless attrs altered: %v", l.Attrs)
	}
}

func TestNestedGroupsAndWith(t *testing.T) {
	lg, _, ring, _ := newTestLogger()
	lg.WithGroup("auth").With("Password", "x1").Info("m", "ok", "v", slog.Group("deep", "RefreshToken", "x2"))
	l := ring.Snapshot()[0]
	auth := l.Attrs["auth"].(map[string]any)
	if auth["Password"] != Mask || auth["ok"] != "v" {
		t.Errorf("auth=%v", auth)
	}
	if auth["deep"].(map[string]any)["RefreshToken"] != Mask {
		t.Errorf("deep=%v", auth["deep"])
	}
}

func TestLevelFilter(t *testing.T) {
	lg, buf, ring, cap := newTestLogger()
	lg.Debug("dbg")
	lg.Warn("w")
	if ring.Len() != 1 || len(cap.lines) != 1 || cap.lines[0].Level != "WARN" {
		t.Fatalf("ring=%d pub=%v", ring.Len(), cap.lines)
	}
	if !strings.Contains(buf.String(), "dbg") {
		t.Error("underlying should still see debug")
	}
	// underlying at info: debug is not enabled anywhere.
	h := New(slog.NewJSONHandler(&bytes.Buffer{}, nil), NewRing(5), nil)
	if h.Enabled(context.Background(), slog.LevelDebug) {
		t.Error("debug should be disabled")
	}
}

func TestRingWrapAndConcurrency(t *testing.T) {
	r := NewRing(500)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				r.Add(push.LogLine{Msg: "x"})
				_ = r.Snapshot()
			}
		})
	}
	wg.Wait()
	if r.Len() != 500 {
		t.Fatalf("len=%d", r.Len())
	}
	r2 := NewRing(3)
	for i := 1; i <= 5; i++ {
		r2.Add(push.LogLine{Msg: fmt.Sprint(i)})
	}
	s := r2.Snapshot()
	if len(s) != 3 || s[0].Msg != "3" || s[2].Msg != "5" {
		t.Fatalf("order: %v", s)
	}
	s[0].Msg = "mutated"
	if r2.Snapshot()[0].Msg != "3" {
		t.Error("snapshot not a copy")
	}
}
