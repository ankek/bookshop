package enrich

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
)

// hangs blocks every call until its context ends.
type hangs struct{}

func (hangs) ID() string { return "hang" }
func (hangs) Search(ctx context.Context, _ provider.Query, _ int) ([]provider.Candidate, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (hangs) Fetch(ctx context.Context, _ string) (provider.Candidate, error) {
	<-ctx.Done()
	return provider.Candidate{}, ctx.Err()
}
func (hangs) FetchCover(context.Context, provider.Candidate) (io.ReadCloser, error) {
	return nil, provider.ErrNotFound
}

// The per-provider timeout (8 s in production) turns a hung provider into an
// UNAVAILABLE status instead of holding the request.
func TestSearchOneTimesOut(t *testing.T) {
	old := candidateTimeout
	candidateTimeout = 30 * time.Millisecond
	t.Cleanup(func() { candidateTimeout = old })

	start := time.Now()
	cands, st := searchOne(context.Background(), hangs{}, provider.Query{Title: "x"}, "stored", metadata.Identity{})
	if time.Since(start) > 2*time.Second {
		t.Fatalf("searchOne took %v", time.Since(start))
	}
	if len(cands) != 0 || st.ID != "hang" || st.Status != StatusUnavailable || st.Error != "timeout" {
		t.Errorf("got %v %+v, want UNAVAILABLE timeout", cands, st)
	}
}
