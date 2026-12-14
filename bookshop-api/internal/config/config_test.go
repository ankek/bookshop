package config

import (
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func setupEnv(t *testing.T) {
	t.Helper()
	d := t.TempDir()
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("LIBRARY_ROOT", d)
	t.Setenv("IMPORT_DIR", d)
	t.Setenv("DATA_DIR", d)
}

func TestTrustedProxies(t *testing.T) {
	setupEnv(t)

	t.Run("unset is empty", func(t *testing.T) {
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if len(c.TrustedProxies) != 0 {
			t.Fatalf("TrustedProxies = %v, want none", c.TrustedProxies)
		}
	})

	t.Run("valid list", func(t *testing.T) {
		t.Setenv("TRUSTED_PROXIES", "10.0.0.0/8, 192.0.2.1")
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		want := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("192.0.2.1/32")}
		if !reflect.DeepEqual(c.TrustedProxies, want) {
			t.Fatalf("TrustedProxies = %v, want %v", c.TrustedProxies, want)
		}
	})

	t.Run("invalid is a startup error naming the variable", func(t *testing.T) {
		t.Setenv("TRUSTED_PROXIES", "10.0.0.0/8,garbage")
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "TRUSTED_PROXIES") || !strings.Contains(err.Error(), "garbage") {
			t.Fatalf("err = %v, want a TRUSTED_PROXIES error naming the bad entry", err)
		}
	})
}

var allEnvKeys = []string{
	"SERVER_ADDR", "LIBRARY_ROOT", "IMPORT_DIR", "DATA_DIR", "DATABASE_URL",
	"LOG_LEVEL", "LOG_FORMAT", "READ_ONLY_STORAGE", "DISK_TYPE",
	"DB_MAX_CONNS", "DB_MIN_CONNS", "ALLOWED_ORIGINS", "TRUSTED_PROXIES",
	"OPENLIBRARY_BASE_URL", "OPENLIBRARY_COVERS_BASE_URL", "GOOGLEBOOKS_BASE_URL",
	"LIBRARY_EXTRA_ROOTS", "LIBRARIES_DIR",
}

// clearEnv blanks every variable Load reads (blank is treated as unset).
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range allEnvKeys {
		t.Setenv(k, "")
	}
}

func TestLoadDefaults(t *testing.T) {
	clearEnv(t)
	d := t.TempDir()
	t.Setenv("DATABASE_URL", "postgres://x")
	t.Setenv("LIBRARY_ROOT", d)
	t.Setenv("IMPORT_DIR", d)
	t.Setenv("DATA_DIR", d)

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":8080" || c.LogLevel != "info" || c.LogFormat != "json" {
		t.Fatalf("string defaults wrong: %+v", c)
	}
	if c.ReadOnlyStorage {
		t.Fatal("ReadOnlyStorage default should be false")
	}
	if c.DBMaxConns != 20 || c.DBMinConns != 5 {
		t.Fatalf("conns = %d/%d, want 20/5", c.DBMaxConns, c.DBMinConns)
	}
	if c.StatementTimeout != 30*time.Second || c.AccessTokenTTL != 15*time.Minute ||
		c.RefreshTokenTTL != 30*24*time.Hour || c.CoverTokenTTL != 5*time.Minute || c.BcryptCost != 10 {
		t.Fatalf("duration/cost defaults wrong: %+v", c)
	}
	if len(c.AllowedOrigins) != 0 || len(c.TrustedProxies) != 0 {
		t.Fatalf("list defaults should be empty: %+v", c)
	}
}

func TestLoadDirectoryDefaults(t *testing.T) {
	clearEnv(t)
	t.Setenv("DATABASE_URL", "postgres://x")
	// Default roots (/library, /import, /app/data) normally do not exist; the
	// error must name each variable and its default path.
	c, err := Load()
	if _, statErr := os.Stat("/library"); statErr == nil {
		t.Skip("/library exists on this host")
	}
	if c == nil {
		t.Fatal("Load returns the config alongside a validation error")
	}
	if c.LibraryRoot != "/library" || c.ImportRoot != "/import" || c.DataDir != "/app/data" {
		t.Fatalf("dir defaults wrong: %q %q %q", c.LibraryRoot, c.ImportRoot, c.DataDir)
	}
	if err == nil || !strings.Contains(err.Error(), "LIBRARY_ROOT=/library is not reachable") {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadOverrides(t *testing.T) {
	setupEnv(t)
	t.Setenv("SERVER_ADDR", ":9999")
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("LOG_FORMAT", "text")
	t.Setenv("DB_MAX_CONNS", "50")
	t.Setenv("DB_MIN_CONNS", "2")
	t.Setenv("ALLOWED_ORIGINS", " https://a.example , ,https://b.example,")

	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":9999" || c.LogLevel != "debug" || c.LogFormat != "text" {
		t.Fatalf("overrides not applied: %+v", c)
	}
	if c.DBMaxConns != 50 || c.DBMinConns != 2 {
		t.Fatalf("conns = %d/%d", c.DBMaxConns, c.DBMinConns)
	}
	want := []string{"https://a.example", "https://b.example"}
	if !reflect.DeepEqual(c.AllowedOrigins, want) {
		t.Fatalf("AllowedOrigins = %v, want %v", c.AllowedOrigins, want)
	}
}

func TestTrustedProxiesBlank(t *testing.T) {
	setupEnv(t)
	for _, v := range []string{"", "   ", " , ,"} {
		t.Setenv("TRUSTED_PROXIES", v)
		c, err := Load()
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if len(c.TrustedProxies) != 0 {
			t.Fatalf("%q: TrustedProxies = %v, want none", v, c.TrustedProxies)
		}
	}
}

func TestReadOnlyStorage(t *testing.T) {
	tests := []struct {
		name     string
		ro, disk string
		want     bool
		errSub   string
	}{
		{"unset", "", "", false, ""},
		{"true", "true", "", true, ""},
		{"one", "1", "", true, ""},
		{"false", "false", "", false, ""},
		{"invalid", "maybe", "", false, "READ_ONLY_STORAGE must be a boolean"},
		{"disk type network", "", "NETWORK", true, ""},
		{"disk type network case-insensitive", "false", "network", true, ""},
		{"disk type local", "", "LOCAL", false, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setupEnv(t)
			t.Setenv("READ_ONLY_STORAGE", tc.ro)
			t.Setenv("DISK_TYPE", tc.disk)
			c, err := Load()
			if tc.errSub != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errSub) {
					t.Fatalf("err = %v, want %q", err, tc.errSub)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.ReadOnlyStorage != tc.want {
				t.Fatalf("ReadOnlyStorage = %v, want %v", c.ReadOnlyStorage, tc.want)
			}
		})
	}
}

func TestIntEnvErrors(t *testing.T) {
	tests := []struct{ key, val, errSub string }{
		{"DB_MAX_CONNS", "abc", "DB_MAX_CONNS must be an integer"},
		{"DB_MIN_CONNS", "1.5", "DB_MIN_CONNS must be an integer"},
		{"DB_MAX_CONNS", "99999999999", "DB_MAX_CONNS must be an integer"},
	}
	for _, tc := range tests {
		t.Run(tc.key+"="+tc.val, func(t *testing.T) {
			setupEnv(t)
			t.Setenv(tc.key, tc.val)
			if _, err := Load(); err == nil || !strings.Contains(err.Error(), tc.errSub) {
				t.Fatalf("err = %v, want %q", err, tc.errSub)
			}
		})
	}
}

func TestValidationErrors(t *testing.T) {
	t.Run("database url required", func(t *testing.T) {
		setupEnv(t)
		t.Setenv("DATABASE_URL", "")
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "DATABASE_URL is required") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("allowed origins refuses wildcard", func(t *testing.T) {
		setupEnv(t)
		t.Setenv("ALLOWED_ORIGINS", "https://a.example,*")
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "ALLOWED_ORIGINS=* is refused") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("min exceeds max", func(t *testing.T) {
		setupEnv(t)
		t.Setenv("DB_MAX_CONNS", "3")
		t.Setenv("DB_MIN_CONNS", "4")
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "DB_MIN_CONNS must not exceed DB_MAX_CONNS") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("missing directory", func(t *testing.T) {
		setupEnv(t)
		missing := filepath.Join(t.TempDir(), "nope")
		t.Setenv("DATA_DIR", missing)
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "DATA_DIR="+missing+" is not reachable") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("directory is a file", func(t *testing.T) {
		setupEnv(t)
		f := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("IMPORT_DIR", f)
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "IMPORT_DIR="+f+" is not a directory") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("errors are joined", func(t *testing.T) {
		c := &Config{AllowedOrigins: []string{"*"}, DBMinConns: 9, DBMaxConns: 1}
		err := c.Validate()
		if err == nil {
			t.Fatal("want error")
		}
		for _, sub := range []string{
			"DATABASE_URL is required",
			"LIBRARY_ROOT must not be empty",
			"IMPORT_DIR must not be empty",
			"DATA_DIR must not be empty",
			"ALLOWED_ORIGINS=* is refused",
			"DB_MIN_CONNS must not exceed DB_MAX_CONNS",
		} {
			if !strings.Contains(err.Error(), sub) {
				t.Errorf("missing %q in %v", sub, err)
			}
		}
	})

	t.Run("valid config passes", func(t *testing.T) {
		d := t.TempDir()
		c := &Config{DatabaseURL: "postgres://x", LibraryRoot: d, ImportRoot: d, DataDir: d, DBMinConns: 1, DBMaxConns: 1}
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestProviderBaseURLs(t *testing.T) {
	t.Run("defaults are the real hosts", func(t *testing.T) {
		clearEnv(t)
		setupEnv(t)
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.OpenLibraryBaseURL != DefaultOpenLibraryBaseURL ||
			c.OpenLibraryCoversBaseURL != DefaultOpenLibraryCoversBaseURL ||
			c.GoogleBooksBaseURL != DefaultGoogleBooksBaseURL {
			t.Fatalf("base URLs = %q %q %q", c.OpenLibraryBaseURL, c.OpenLibraryCoversBaseURL, c.GoogleBooksBaseURL)
		}
	})

	t.Run("overrides drop the trailing slash", func(t *testing.T) {
		clearEnv(t)
		setupEnv(t)
		t.Setenv("OPENLIBRARY_BASE_URL", "http://127.0.0.1:9001/")
		t.Setenv("OPENLIBRARY_COVERS_BASE_URL", "http://127.0.0.1:9002/covers/")
		t.Setenv("GOOGLEBOOKS_BASE_URL", "https://gb.test")
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.OpenLibraryBaseURL != "http://127.0.0.1:9001" ||
			c.OpenLibraryCoversBaseURL != "http://127.0.0.1:9002/covers" ||
			c.GoogleBooksBaseURL != "https://gb.test" {
			t.Fatalf("base URLs = %q %q %q", c.OpenLibraryBaseURL, c.OpenLibraryCoversBaseURL, c.GoogleBooksBaseURL)
		}
	})

	tests := []struct{ key, val, errSub string }{
		{"OPENLIBRARY_BASE_URL", "ftp://x", "OPENLIBRARY_BASE_URL: must use the http or https scheme"},
		{"OPENLIBRARY_BASE_URL", "openlibrary.org", "OPENLIBRARY_BASE_URL: must use the http or https scheme"},
		{"OPENLIBRARY_COVERS_BASE_URL", "https://", "OPENLIBRARY_COVERS_BASE_URL: must include a host"},
		{"GOOGLEBOOKS_BASE_URL", "https://u:p@gb.test", "GOOGLEBOOKS_BASE_URL: must not include credentials"},
		{"GOOGLEBOOKS_BASE_URL", "https://gb.test?key=x", "GOOGLEBOOKS_BASE_URL: must not include a query"},
		{"GOOGLEBOOKS_BASE_URL", "https://gb.test#frag", "GOOGLEBOOKS_BASE_URL: must not include a query"},
		{"GOOGLEBOOKS_BASE_URL", "http://[::1", "GOOGLEBOOKS_BASE_URL: must be an absolute http(s) URL"},
	}
	for _, tc := range tests {
		t.Run(tc.key+"="+tc.val, func(t *testing.T) {
			clearEnv(t)
			setupEnv(t)
			t.Setenv(tc.key, tc.val)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), tc.errSub) {
				t.Fatalf("err = %v, want %q", err, tc.errSub)
			}
		})
	}

	t.Run("empty value in a hand-built config is accepted", func(t *testing.T) {
		if err := validateBaseURL(""); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLibraryExtraRoots(t *testing.T) {
	setupEnv(t)

	t.Run("unset is empty", func(t *testing.T) {
		clearEnvKey(t, "LIBRARY_EXTRA_ROOTS")
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.LibraryExtraRoots != "" {
			t.Fatalf("LibraryExtraRoots = %q, want empty", c.LibraryExtraRoots)
		}
	})

	for _, raw := range []string{"/mnt/a:ro,/mnt/b", " /mnt/a:ro , /mnt/b ", "none", "NONE"} {
		t.Run("raw value surfaced: "+raw, func(t *testing.T) {
			t.Setenv("LIBRARY_EXTRA_ROOTS", raw)
			c, err := Load()
			if err != nil {
				t.Fatalf("Load must not validate the roots (discovery does): %v", err)
			}
			if c.LibraryExtraRoots != raw {
				t.Fatalf("LibraryExtraRoots = %q, want the raw value %q", c.LibraryExtraRoots, raw)
			}
		})
	}
}

func TestLibrariesDir(t *testing.T) {
	setupEnv(t)

	t.Run("unset: default and not set", func(t *testing.T) {
		clearEnvKey(t, "LIBRARIES_DIR")
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.LibrariesDir != "/libraries" || c.LibrariesDirSet {
			t.Fatalf("LibrariesDir = %q set=%v, want /libraries false", c.LibrariesDir, c.LibrariesDirSet)
		}
	})

	t.Run("empty counts as unset", func(t *testing.T) {
		t.Setenv("LIBRARIES_DIR", "")
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.LibrariesDir != "/libraries" || c.LibrariesDirSet {
			t.Fatalf("LibrariesDir = %q set=%v, want /libraries false", c.LibrariesDir, c.LibrariesDirSet)
		}
	})

	t.Run("whitespace-only counts as unset (A58)", func(t *testing.T) {
		t.Setenv("LIBRARIES_DIR", " \t ")
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.LibrariesDir != "/libraries" || c.LibrariesDirSet {
			t.Fatalf("LibrariesDir = %q set=%v, want /libraries false", c.LibrariesDir, c.LibrariesDirSet)
		}
	})

	t.Run("explicit value surfaced raw and flagged set", func(t *testing.T) {
		t.Setenv("LIBRARIES_DIR", "/mnt/disks")
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.LibrariesDir != "/mnt/disks" || !c.LibrariesDirSet {
			t.Fatalf("LibrariesDir = %q set=%v, want /mnt/disks true", c.LibrariesDir, c.LibrariesDirSet)
		}
	})

	t.Run("none is surfaced raw and flagged set", func(t *testing.T) {
		t.Setenv("LIBRARIES_DIR", "none")
		c, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if c.LibrariesDir != "none" || !c.LibrariesDirSet {
			t.Fatalf("LibrariesDir = %q set=%v, want none true", c.LibrariesDir, c.LibrariesDirSet)
		}
	})

	t.Run("a missing directory is not a Load error", func(t *testing.T) {
		t.Setenv("LIBRARIES_DIR", filepath.Join(t.TempDir(), "absent"))
		if _, err := Load(); err != nil {
			t.Fatalf("directory validation belongs to root discovery, not Load: %v", err)
		}
	})
}

// clearEnvKey unsets one variable for the duration of the test.
func clearEnvKey(t *testing.T, key string) {
	t.Helper()
	old, had := os.LookupEnv(key)
	os.Unsetenv(key)
	t.Cleanup(func() {
		if had {
			os.Setenv(key, old)
		}
	})
}
