// Package config loads configuration from the environment and validates it at
// startup.
//
// input.md §4 (OBSERVABILITY AND CONFIGURATION): configuration is
// environment-variable first with documented precedence; validate at startup
// and fail fast on an unreachable content root, a bad database connection
// string, or an unsafe cross-origin setting.
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bookshop-app/bookshop/internal/clientip"
)

// Config is the fully resolved application configuration.
type Config struct {
	// Server
	Addr string

	// Directory contract (C1, C2). These are mount roots, not libraries.
	LibraryRoot string
	ImportRoot  string
	DataDir     string

	// DiskType NETWORK activates safe mode: no file writes, no reorganization.
	// reverse-engineering.md §6.2 — the failure mode on network storage is
	// silent corruption, so this is a kill switch rather than a hint.
	ReadOnlyStorage bool

	// LibraryExtraRoots is the raw LIBRARY_EXTRA_ROOTS value; LibrariesDir is
	// the raw LIBRARIES_DIR value (default /libraries) and LibrariesDirSet is
	// true only when the env var is present and non-empty after trimming.
	// Both are validated by pathx.DiscoverRoots, never by Load.
	LibraryExtraRoots string
	LibrariesDir      string
	LibrariesDirSet   bool

	// Database
	DatabaseURL      string
	DBMaxConns       int32
	DBMinConns       int32
	StatementTimeout time.Duration

	// Auth
	AccessTokenTTL  time.Duration
	RefreshTokenTTL time.Duration
	// CoverTokenTTL bounds the scoped query-parameter tokens on media routes.
	// They are bound to one resource and expire in minutes (input.md §4).
	CoverTokenTTL time.Duration
	BcryptCost    int

	// AllowedOrigins defaults to empty, meaning same-origin only.
	// The Java app defaulted to "*" for backward compatibility and merely
	// logged a warning; input.md §4 (SECURITY) reverses that default
	// deliberately.
	AllowedOrigins []string

	// TrustedProxies is the TRUSTED_PROXIES list (comma-separated CIDRs or IPs,
	// default empty). X-Forwarded-For is honoured only from these peers.
	TrustedProxies []netip.Prefix

	// Observability
	LogLevel  string
	LogFormat string

	// Metadata provider base URLs (A40). They exist for e2e and tests; the
	// defaults are the real hosts. Values carry no trailing slash.
	OpenLibraryBaseURL       string
	OpenLibraryCoversBaseURL string
	GoogleBooksBaseURL       string
}

// Default metadata provider base URLs (A40).
const (
	DefaultOpenLibraryBaseURL       = "https://openlibrary.org"
	DefaultOpenLibraryCoversBaseURL = "https://covers.openlibrary.org"
	DefaultGoogleBooksBaseURL       = "https://www.googleapis.com"
)

// Load reads configuration from the environment, applying defaults.
func Load() (*Config, error) {
	c := &Config{
		Addr:             env("SERVER_ADDR", ":8080"),
		LibraryRoot:      env("LIBRARY_ROOT", "/library"),
		ImportRoot:       env("IMPORT_DIR", "/import"),
		DataDir:          env("DATA_DIR", "/app/data"),
		DatabaseURL:      env("DATABASE_URL", ""),
		LogLevel:         env("LOG_LEVEL", "info"),
		LogFormat:        env("LOG_FORMAT", "json"),
		StatementTimeout: 30 * time.Second, // matches the Java app's query timeout
		AccessTokenTTL:   15 * time.Minute,
		RefreshTokenTTL:  30 * 24 * time.Hour,
		CoverTokenTTL:    5 * time.Minute,
		BcryptCost:       10, // preserved from BCryptPasswordEncoder's default

		OpenLibraryBaseURL:       strings.TrimRight(env("OPENLIBRARY_BASE_URL", DefaultOpenLibraryBaseURL), "/"),
		OpenLibraryCoversBaseURL: strings.TrimRight(env("OPENLIBRARY_COVERS_BASE_URL", DefaultOpenLibraryCoversBaseURL), "/"),
		GoogleBooksBaseURL:       strings.TrimRight(env("GOOGLEBOOKS_BASE_URL", DefaultGoogleBooksBaseURL), "/"),
	}

	// Raw and untrimmed: pathx owns the grammar (none sentinel, :ro, ...).
	c.LibraryExtraRoots = os.Getenv("LIBRARY_EXTRA_ROOTS")
	c.LibrariesDir = "/libraries"
	if v, ok := os.LookupEnv("LIBRARIES_DIR"); ok && strings.TrimSpace(v) != "" {
		c.LibrariesDir, c.LibrariesDirSet = strings.TrimSpace(v), true
	}

	var err error
	if c.ReadOnlyStorage, err = envBool("READ_ONLY_STORAGE", false); err != nil {
		return nil, err
	}
	// DISK_TYPE=NETWORK is the name the Java app used; honor it as an alias so
	// an existing operator's compose file keeps working.
	if strings.EqualFold(env("DISK_TYPE", ""), "NETWORK") {
		c.ReadOnlyStorage = true
	}

	if c.DBMaxConns, err = envInt32("DB_MAX_CONNS", 20); err != nil {
		return nil, err
	}
	if c.DBMinConns, err = envInt32("DB_MIN_CONNS", 5); err != nil {
		return nil, err
	}
	if v := env("ALLOWED_ORIGINS", ""); v != "" {
		for o := range strings.SplitSeq(v, ",") {
			if o = strings.TrimSpace(o); o != "" {
				c.AllowedOrigins = append(c.AllowedOrigins, o)
			}
		}
	}

	if c.TrustedProxies, err = clientip.ParseTrustedProxies(env("TRUSTED_PROXIES", "")); err != nil {
		return nil, fmt.Errorf("TRUSTED_PROXIES: %w", err)
	}

	return c, c.Validate()
}

// Validate fails fast on configuration that would produce a broken or unsafe
// runtime.
func (c *Config) Validate() error {
	var errs []error

	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("DATABASE_URL is required"))
	}

	for name, dir := range map[string]string{
		"LIBRARY_ROOT": c.LibraryRoot,
		"IMPORT_DIR":   c.ImportRoot,
		"DATA_DIR":     c.DataDir,
	} {
		if dir == "" {
			errs = append(errs, fmt.Errorf("%s must not be empty", name))
			continue
		}
		info, err := os.Stat(dir)
		if err != nil {
			// A missing content root means every scan silently finds nothing.
			// That is exactly the mass-delete scenario the scan guard exists
			// to prevent, so refuse to start instead.
			errs = append(errs, fmt.Errorf("%s=%s is not reachable: %w", name, dir, err))
			continue
		}
		if !info.IsDir() {
			errs = append(errs, fmt.Errorf("%s=%s is not a directory", name, dir))
		}
	}

	for _, o := range c.AllowedOrigins {
		if o == "*" {
			errs = append(errs, errors.New(
				"ALLOWED_ORIGINS=* is refused: set explicit origins, or leave it unset for same-origin"))
		}
	}

	if c.DBMinConns > c.DBMaxConns {
		errs = append(errs, errors.New("DB_MIN_CONNS must not exceed DB_MAX_CONNS"))
	}

	for _, b := range []struct{ name, val string }{
		{"OPENLIBRARY_BASE_URL", c.OpenLibraryBaseURL},
		{"OPENLIBRARY_COVERS_BASE_URL", c.OpenLibraryCoversBaseURL},
		{"GOOGLEBOOKS_BASE_URL", c.GoogleBooksBaseURL},
	} {
		if err := validateBaseURL(b.val); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", b.name, err))
		}
	}

	return errors.Join(errs...)
}

// validateBaseURL accepts an absolute http(s) URL with a host and nothing
// that would be silently dropped or leak into logs: no userinfo, query or
// fragment. An empty value is accepted because Load substitutes the default.
func validateBaseURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("must be an absolute http(s) URL")
	}
	switch {
	case u.Scheme != "http" && u.Scheme != "https":
		return errors.New("must use the http or https scheme")
	case u.Host == "":
		return errors.New("must include a host")
	case u.User != nil:
		return errors.New("must not include credentials")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return errors.New("must not include a query or fragment")
	}
	return nil
}

func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) (bool, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean: %w", key, err)
	}
	return b, nil
}

func envInt32(key string, def int32) (int32, error) {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(v, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", key, err)
	}
	return int32(n), nil
}
