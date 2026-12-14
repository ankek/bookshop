package main

import (
	"context"
	"slices"
	"testing"

	"github.com/bookshop-app/bookshop/internal/config"
	"github.com/bookshop-app/bookshop/internal/metadata/enrich"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
)

// T028: production wires both providers, enabled with the shipped defaults,
// and the manager satisfies the service's provider seam (the cover fetch by
// {provider, externalId} depends on it).
func TestNewProviderManagerWiresBothProviders(t *testing.T) {
	cfg := &config.Config{
		OpenLibraryBaseURL:       config.DefaultOpenLibraryBaseURL,
		OpenLibraryCoversBaseURL: config.DefaultOpenLibraryCoversBaseURL,
		GoogleBooksBaseURL:       config.DefaultGoogleBooksBaseURL,
	}
	m := newProviderManager(cfg, "1.2.3", nil)
	var _ enrich.CoverProviders = m

	reg, err := m.Registry(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := reg.IDs(); !slices.Equal(got, []string{provider.OpenLibrary, provider.GoogleBooks}) {
		t.Fatalf("ids = %v", got)
	}
	if n := len(reg.Enabled()); n != 2 {
		t.Errorf("enabled providers = %d, want 2", n)
	}
}

func TestNewProviderManagerRejectsBadBaseURL(t *testing.T) {
	cfg := &config.Config{OpenLibraryBaseURL: "ftp://nope", GoogleBooksBaseURL: config.DefaultGoogleBooksBaseURL}
	if _, err := newProviderManager(cfg, "dev", nil).Registry(context.Background()); err == nil {
		t.Error("a bad provider base URL must fail the registry build")
	}
}
