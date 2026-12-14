// Package logtail tees slog records into a redacted, bounded live-log feed.
package logtail

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Mask replaces every redacted value.
const Mask = "[REDACTED]"

// deniedKeys is the case-insensitive key denylist. Keys are compared after
// lower-casing and removing '_', '-' and '.', so refresh_token, Refresh-Token
// and refreshToken all match "refreshtoken". Matching is exact, never
// substring: "tokenizer" is not "token".
var deniedKeys = func() map[string]struct{} {
	m := map[string]struct{}{}
	for _, k := range []string{
		"password", "token", "refreshToken", "accessToken", "authorization",
		"secret", "DATABASE_URL", "coverToken",
	} {
		m[normKey(k)] = struct{}{}
	}
	return m
}()

func normKey(k string) string {
	k = strings.ToLower(k)
	return strings.NewReplacer("_", "", "-", "", ".", "").Replace(k)
}

// IsDeniedKey reports whether a log attribute key must have its value masked.
func IsDeniedKey(key string) bool {
	_, ok := deniedKeys[normKey(key)]
	return ok
}

var (
	jwtRe = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*`)
	// scheme://user:pass@ for postgres/postgresql URLs.
	dbURLRe = regexp.MustCompile(`(?i)(postgres(?:ql)?://)[^\s/@:]*:[^\s@/]*@`)
	// token-ish query parameters or key=value pairs inside free text.
	kvRe = regexp.MustCompile(`(?i)\b(password|token|refresh_?token|access_?token|cover_?token|secret|authorization)=([^&\s"']+)`)
	// "Bearer xxx" credentials.
	bearerRe = regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._~+/=-]{8,}`)
)

// RedactString masks secret-looking substrings inside s.
func RedactString(s string) string {
	if s == "" {
		return s
	}
	s = jwtRe.ReplaceAllString(s, Mask)
	s = dbURLRe.ReplaceAllString(s, "${1}"+Mask+"@")
	s = kvRe.ReplaceAllString(s, "${1}="+Mask)
	s = bearerRe.ReplaceAllString(s, "${1} "+Mask)
	return s
}

// RedactValue returns a JSON-safe, redacted copy of v. Maps and slices are
// walked recursively; map keys are checked against the denylist.
func RedactValue(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return RedactString(x)
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return x
	case time.Time:
		return x.UTC().Format(time.RFC3339Nano)
	case time.Duration:
		return x.String()
	case error:
		return RedactString(x.Error())
	case map[string]any:
		return RedactMap(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = RedactValue(e)
		}
		return out
	case []string:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = RedactString(e)
		}
		return out
	default:
		return RedactString(fmt.Sprint(x))
	}
}

// RedactMap returns a redacted deep copy of m.
func RedactMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if IsDeniedKey(k) {
			out[k] = Mask
			continue
		}
		out[k] = RedactValue(v)
	}
	return out
}
