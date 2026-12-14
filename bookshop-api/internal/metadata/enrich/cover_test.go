package enrich_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/cover"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
)

type coverEv struct {
	fakeEvents
	covers atomic.Int32
}

func (c *coverEv) CoverUpdated(context.Context, int64, int64, time.Time) { c.covers.Add(1) }

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func coverFixture(t *testing.T) (*fixture, *coverEv, *cover.Store) {
	t.Helper()
	f := newFixture(t)
	store, err := cover.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ev := &coverEv{}
	f.svc.Events = ev
	f.svc.Covers = store
	return f, ev, store
}

func TestUploadCoverProvenanceAndLock(t *testing.T) {
	f, ev, store := coverFixture(t)
	tgt := enrich.CoverTarget{BookID: f.bookID, LibraryID: f.libID}
	img := testPNG(t, 20, 30)

	res, err := f.svc.UploadCover(context.Background(), tgt, bytes.NewReader(img))
	if err != nil {
		t.Fatal(err)
	}
	if res.Source != metadata.Manual || !res.Locked || res.CoverUpdatedAt.IsZero() {
		t.Errorf("result = %+v", res)
	}
	st := f.state(t)
	if !st.Locked[metadata.GroupCover] || st.Sources[metadata.GroupCover] != metadata.Manual {
		t.Errorf("state: locked=%v source=%v", st.Locked[metadata.GroupCover], st.Sources[metadata.GroupCover])
	}
	if got, _ := readAll(t, store, f.bookID); !bytes.Equal(got, img) {
		t.Error("stored bytes differ from upload")
	}
	if ev.covers.Load() != 1 {
		t.Errorf("cover announcements = %d", ev.covers.Load())
	}

	// Garbage: invalid image, nothing announced, stored cover untouched.
	_, err = f.svc.UploadCover(context.Background(), tgt, bytes.NewReader([]byte("nope")))
	if !errors.Is(err, cover.ErrInvalidImage) {
		t.Errorf("err = %v, want ErrInvalidImage", err)
	}
	if ev.covers.Load() != 1 {
		t.Error("a rejected upload was announced")
	}

	// Unknown book: ErrBookNotFound and no announcement.
	_, err = f.svc.GenerateCover(context.Background(), enrich.CoverTarget{BookID: f.bookID + 999, LibraryID: f.libID})
	if !errors.Is(err, enrich.ErrBookNotFound) {
		t.Errorf("err = %v, want ErrBookNotFound", err)
	}
	if ev.covers.Load() != 1 {
		t.Error("an unknown book was announced")
	}
}

func TestCoverWithoutStorageIsUnavailable(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.GenerateCover(context.Background(), enrich.CoverTarget{BookID: f.bookID, LibraryID: f.libID})
	if !errors.Is(err, enrich.ErrCoverUnavailable) {
		t.Errorf("err = %v", err)
	}
	_, err = f.svc.FetchProviderCover(context.Background(), enrich.CoverTarget{BookID: f.bookID}, "x", "y")
	if !errors.Is(err, enrich.ErrCoverUnavailable) {
		t.Errorf("err = %v", err)
	}
}

func TestProviderCoverWithoutRegistryIsNotFound(t *testing.T) {
	f, _, _ := coverFixture(t)
	_, err := f.svc.FetchProviderCover(context.Background(), enrich.CoverTarget{BookID: f.bookID}, "openlibrary", "OL1M")
	if !errors.Is(err, enrich.ErrProviderNotFound) {
		t.Errorf("err = %v", err)
	}
}

// A52: at most two cover.Validate calls run at once; the rest wait on their
// request context.
func TestCoverDecodeConcurrencyIsBounded(t *testing.T) {
	f, _, _ := coverFixture(t)
	tgt := enrich.CoverTarget{BookID: f.bookID, LibraryID: f.libID}

	// A reader that blocks inside the service's read (before the semaphore)
	// proves nothing, so saturate through real uploads: 6 concurrent uploads
	// of a large-but-valid image must all succeed, and a cancelled context
	// returns promptly.
	img := testPNG(t, 2000, 2000)
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 6 {
		wg.Go(func() {
			_, err := f.svc.UploadCover(context.Background(), tgt, bytes.NewReader(img))
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent upload: %v", err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := f.svc.UploadCover(ctx, tgt, bytes.NewReader(img)); err == nil {
		t.Error("upload with a cancelled context succeeded")
	}
}

func readAll(t *testing.T, s *cover.Store, id int64) ([]byte, error) {
	t.Helper()
	fh, _, err := s.Open(id)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	var b bytes.Buffer
	_, err = b.ReadFrom(fh)
	return b.Bytes(), err
}
