// Package googlebooks is the Google Books metadata adapter (FR-016).
//
// It answers provider.Provider from the public Books API v1:
//
//   - Search: GET {base}/books/v1/volumes?q=isbn:<isbn> for an ISBN query,
//     falling back to (or using directly) q=intitle:"…" inauthor:"…";
//   - Fetch:  GET {base}/books/v1/volumes/{id};
//   - FetchCover: GET of the candidate's imageLinks URL on the Google image
//     host allowlist.
//
// The optional API key is never part of a URL this package builds: the API
// client is wrapped with provider.WithKey, so the key is added by
// provider.KeyTransport on the outgoing clone only and never reaches errors,
// logs or resp.Request (A22, NFR-04). Cover requests use the un-keyed client,
// so the key never leaves for the image host.
//
// Errors are plain: provider.CheckStatus statuses, provider.ErrNotFound, and
// transport/decoding errors. A 403 whose body says the quota is exhausted
// (rateLimitExceeded, dailyLimitExceeded, ...) is reported as a 429
// *provider.StatusError so provider.Guarded classifies it as rate_limited.
package googlebooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bookshop-app/bookshop/internal/config"
	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
)

// DefaultBaseURL is the real Books API host.
const DefaultBaseURL = config.DefaultGoogleBooksBaseURL

// Limits.
const (
	// MaxCoverBytes caps a cover download (10 MB).
	MaxCoverBytes = 10 << 20
	// MaxCategories caps the categories group.
	MaxCategories = 10
	// maxAPIBody caps a JSON answer.
	maxAPIBody = 4 << 20
	// maxErrorBody caps the part of an error body read for the quota reason.
	maxErrorBody = 64 << 10
	// maxRedirects caps cover redirects.
	maxRedirects = 5
)

// DefaultCoverHosts are the Google image hosts imageLinks point at.
var DefaultCoverHosts = []string{"books.google.com", "books.googleusercontent.com"}

var (
	// ErrInvalidID is returned for an externalId that is not a Google volume
	// id. It unwraps to provider.ErrNotFound: no such record can exist.
	ErrInvalidID = fmt.Errorf("%w: invalid google books volume id", provider.ErrNotFound)
	// ErrCoverRefused: the cover URL (or a redirect) is not https on the
	// cover host allowlist.
	ErrCoverRefused = errors.New("googlebooks: cover url refused")
	// ErrCoverTooLarge: the cover exceeds MaxCoverBytes.
	ErrCoverTooLarge = errors.New("googlebooks: cover exceeds size limit")
	// ErrRedirectRefused: an API redirect leaves the configured API host.
	ErrRedirectRefused = errors.New("googlebooks: redirect refused")
)

// volumeIDPattern is Google's volume id: 12 characters of [A-Za-z0-9_-].
var volumeIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{12}$`)

// ValidVolumeID reports whether id has the Google volume id format.
func ValidVolumeID(id string) bool { return volumeIDPattern.MatchString(id) }

// quotaReasons are the Google error reasons that mean "quota exhausted".
var quotaReasons = map[string]bool{
	"ratelimitexceeded":     true,
	"userratelimitexceeded": true,
	"dailylimitexceeded":    true,
	"quotaexceeded":         true,
	"rate_limit_exceeded":   true,
	"resource_exhausted":    true,
}

// Options configures New.
type Options struct {
	// BaseURL is the API base without a trailing slash; "" selects
	// DefaultBaseURL. A non-default host is added to the cover allowlist so
	// an e2e stub can serve covers too.
	BaseURL string
	// CoverHosts replaces DefaultCoverHosts (host or host:port).
	CoverHosts []string
	// AllowHTTPCovers accepts http cover URLs. Tests only.
	AllowHTTPCovers bool
}

// Client is the Google Books adapter. It is safe for concurrent use.
type Client struct {
	base       *url.URL
	api        *http.Client // carries the key via KeyTransport
	cover      *http.Client // never carries the key
	coverHosts []string
	allowHTTP  bool
}

var _ provider.Provider = (*Client)(nil)

// New builds the adapter on hc (the shared provider client). key may be "".
func New(hc *http.Client, key string, o Options) (*Client, error) {
	if hc == nil {
		return nil, errors.New("googlebooks: nil http client")
	}
	raw := strings.TrimRight(o.BaseURL, "/")
	if raw == "" {
		raw = DefaultBaseURL
	}
	base, err := url.Parse(raw)
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" || base.User != nil || base.RawQuery != "" {
		return nil, errors.New("googlebooks: invalid base url")
	}
	hosts := o.CoverHosts
	if len(hosts) == 0 {
		hosts = DefaultCoverHosts
	}
	hosts = slices.Clone(hosts)
	def, _ := url.Parse(DefaultBaseURL)
	if !strings.EqualFold(base.Host, def.Host) {
		hosts = append(hosts, base.Host)
	}
	for i := range hosts {
		hosts[i] = strings.ToLower(hosts[i])
	}

	c := &Client{base: base, coverHosts: hosts, allowHTTP: o.AllowHTTPCovers}

	api := *provider.WithKey(hc, provider.GoogleBooksKeyParam, key)
	api.CheckRedirect = c.checkAPIRedirect
	c.api = &api

	cover := *hc
	cover.CheckRedirect = c.checkCoverRedirect
	c.cover = &cover
	return c, nil
}

// NewFactory returns a provider.Factory for the given options; it applies the
// API key from the settings entry when one is set.
func NewFactory(o Options) provider.Factory {
	return func(s provider.ProviderSettings, hc *http.Client) (provider.Provider, error) {
		return New(hc, s.APIKey, o)
	}
}

// Factory builds the adapter against DefaultBaseURL.
func Factory(s provider.ProviderSettings, hc *http.Client) (provider.Provider, error) {
	return New(hc, s.APIKey, Options{})
}

// ID implements provider.Provider.
func (c *Client) ID() string { return provider.GoogleBooks }

// Search implements provider.Provider. An ISBN query that finds nothing falls
// back to the title/author query when one is available.
func (c *Client) Search(ctx context.Context, q provider.Query, limit int) ([]provider.Candidate, error) {
	if limit <= 0 || limit > provider.MaxCandidates {
		limit = provider.MaxCandidates
	}
	var queries []string
	if isbn := isbnTerm(q.ISBN); isbn != "" {
		queries = append(queries, "isbn:"+isbn)
	}
	if t := textQuery(q); t != "" {
		queries = append(queries, t)
	}
	out := []provider.Candidate{}
	for _, term := range queries {
		v := url.Values{}
		v.Set("q", term)
		v.Set("maxResults", strconv.Itoa(limit))
		v.Set("printType", "books")
		if lang := strings.TrimSpace(q.Language); lang != "" {
			if tag, err := metadata.ValidateLanguage(lang); err == nil {
				v.Set("langRestrict", tag)
			}
		}
		var list volumeList
		if err := c.getJSON(ctx, "books/v1/volumes", v, &list); err != nil {
			if errors.Is(err, provider.ErrNotFound) {
				continue // a 404 on a search is "no hit"
			}
			return nil, err
		}
		for _, vol := range list.Items {
			if len(out) == limit {
				break
			}
			if cand, ok := c.candidate(vol); ok {
				out = append(out, cand)
			}
		}
		if len(out) > 0 {
			break
		}
	}
	return out, nil
}

// Fetch implements provider.Provider.
func (c *Client) Fetch(ctx context.Context, externalID string) (provider.Candidate, error) {
	if !ValidVolumeID(externalID) {
		return provider.Candidate{}, ErrInvalidID
	}
	var vol volume
	if err := c.getJSON(ctx, "books/v1/volumes/"+url.PathEscape(externalID), nil, &vol); err != nil {
		return provider.Candidate{}, err
	}
	cand, ok := c.candidate(vol)
	if !ok {
		return provider.Candidate{}, errors.New("googlebooks: volume without id")
	}
	return cand, nil
}

// FetchCover implements provider.Provider. A candidate without a CoverURL is
// fetched by ExternalID first; no cover is provider.ErrNotFound.
func (c *Client) FetchCover(ctx context.Context, cand provider.Candidate) (io.ReadCloser, error) {
	raw := cand.CoverURL
	if raw == "" && cand.ExternalID != "" {
		full, err := c.Fetch(ctx, cand.ExternalID)
		if err != nil {
			return nil, err
		}
		raw = full.CoverURL
	}
	if raw == "" {
		return nil, provider.ErrNotFound
	}
	u, err := url.Parse(raw)
	if err != nil || !c.coverAllowed(u) {
		return nil, ErrCoverRefused
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ErrCoverRefused
	}
	req.Header.Set("Accept", "image/*")
	resp, err := c.cover.Do(req)
	if err != nil {
		if errors.Is(err, ErrCoverRefused) {
			return nil, ErrCoverRefused
		}
		return nil, err
	}
	if err := provider.CheckStatus(resp); err != nil {
		drainClose(resp.Body)
		return nil, err
	}
	if resp.ContentLength > MaxCoverBytes {
		drainClose(resp.Body)
		return nil, ErrCoverTooLarge
	}
	return &capped{rc: resp.Body, left: MaxCoverBytes}, nil
}

// ---- HTTP ------------------------------------------------------------------

// endpoint appends an already-escaped path to the base URL.
func (c *Client) endpoint(path string) (*url.URL, error) {
	return url.Parse(strings.TrimRight(c.base.String(), "/") + "/" + path)
}

func (c *Client) getJSON(ctx context.Context, path string, q url.Values, dst any) error {
	u, err := c.endpoint(path)
	if err != nil {
		return err
	}
	if q != nil {
		u.RawQuery = q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.api.Do(req)
	if err != nil {
		return err
	}
	defer drainClose(resp.Body)
	if err := statusError(resp); err != nil {
		return err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIBody+1))
	if err != nil {
		return err
	}
	if len(body) > maxAPIBody {
		return errors.New("googlebooks: response too large")
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return errors.New("googlebooks: malformed response")
	}
	return nil
}

// statusError is provider.CheckStatus plus the quota rule: a 403 whose body
// names an exhausted quota is reported as 429.
func statusError(resp *http.Response) error {
	err := provider.CheckStatus(resp)
	var se *provider.StatusError
	if !errors.As(err, &se) || se.Status != http.StatusForbidden {
		return err
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if isQuotaError(b) {
		return &provider.StatusError{Status: http.StatusTooManyRequests}
	}
	return err
}

// apiError is Google's JSON error envelope (both the legacy errors[] and the
// newer google.rpc details[] forms).
type apiError struct {
	Error struct {
		Code   int    `json:"code"`
		Status string `json:"status"`
		Errors []struct {
			Reason string `json:"reason"`
		} `json:"errors"`
		Details []struct {
			Reason string `json:"reason"`
		} `json:"details"`
	} `json:"error"`
}

func isQuotaError(body []byte) bool {
	var e apiError
	if json.Unmarshal(body, &e) != nil {
		return false
	}
	if quotaReasons[strings.ToLower(e.Error.Status)] {
		return true
	}
	for _, r := range e.Error.Errors {
		if quotaReasons[strings.ToLower(r.Reason)] {
			return true
		}
	}
	for _, r := range e.Error.Details {
		if quotaReasons[strings.ToLower(r.Reason)] {
			return true
		}
	}
	return false
}

// checkAPIRedirect keeps keyed requests on the API host: KeyTransport would
// add the key to any redirect target.
func (c *Client) checkAPIRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects || req.URL.Scheme != c.base.Scheme || !strings.EqualFold(req.URL.Host, c.base.Host) {
		return ErrRedirectRefused
	}
	return nil
}

func (c *Client) checkCoverRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects || !c.coverAllowed(req.URL) {
		return ErrCoverRefused
	}
	return nil
}

// coverAllowed: https (http only with the test override), no userinfo, host
// on the allowlist.
func (c *Client) coverAllowed(u *url.URL) bool {
	if u == nil || u.User != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !c.allowHTTP {
			return false
		}
	default:
		return false
	}
	return slices.Contains(c.coverHosts, strings.ToLower(u.Host))
}

func drainClose(rc io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(rc, maxErrorBody))
	_ = rc.Close()
}

// capped fails a read that goes past the size limit.
type capped struct {
	rc   io.ReadCloser
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, ErrCoverTooLarge
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.rc.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return 0, ErrCoverTooLarge
	}
	return n, err
}

func (c *capped) Close() error { return c.rc.Close() }

// ---- mapping ---------------------------------------------------------------

type volumeList struct {
	TotalItems int      `json:"totalItems"`
	Items      []volume `json:"items"`
}

type volume struct {
	ID         string     `json:"id"`
	VolumeInfo volumeInfo `json:"volumeInfo"`
}

type volumeInfo struct {
	Title               string   `json:"title"`
	Subtitle            string   `json:"subtitle"`
	Authors             []string `json:"authors"`
	Publisher           string   `json:"publisher"`
	PublishedDate       string   `json:"publishedDate"`
	Description         string   `json:"description"`
	IndustryIdentifiers []struct {
		Type       string `json:"type"`
		Identifier string `json:"identifier"`
	} `json:"industryIdentifiers"`
	PageCount  int               `json:"pageCount"`
	Categories []string          `json:"categories"`
	ImageLinks map[string]string `json:"imageLinks"`
	Language   string            `json:"language"`
}

// candidate maps one volume. Values the provider does not have stay absent.
func (c *Client) candidate(v volume) (provider.Candidate, bool) {
	if !ValidVolumeID(v.ID) {
		return provider.Candidate{}, false
	}
	in := v.VolumeInfo
	cand := provider.NewCandidate(provider.GoogleBooks, v.ID)
	cand.Set(metadata.GroupTitle, truncate(in.Title, metadata.MaxTitle))
	cand.Set(metadata.GroupSubtitle, truncate(in.Subtitle, metadata.MaxShortText))
	cand.SetList(metadata.GroupAuthors, cleanList(in.Authors, 0))
	cand.Set(metadata.GroupDescription, truncate(StripHTML(in.Description), metadata.MaxDescription))
	cand.Set(metadata.GroupPublisher, truncate(in.Publisher, metadata.MaxShortText))
	cand.Set(metadata.GroupPublishedDate, publishedDate(in.PublishedDate))
	if in.PageCount > 0 {
		cand.Set(metadata.GroupPageCount, strconv.Itoa(in.PageCount))
	}
	if lang, err := metadata.ValidateLanguage(strings.TrimSpace(in.Language)); err == nil && in.Language != "" && lang != "und" {
		cand.Set(metadata.GroupLanguage, lang)
	}
	cand.SetList(metadata.GroupCategories, cleanList(in.Categories, MaxCategories))

	var isbn10, isbn13 string
	for _, id := range in.IndustryIdentifiers {
		switch id.Type {
		case "ISBN_13":
			if d, err := metadata.ValidISBN13(id.Identifier); err == nil && isbn13 == "" {
				isbn13 = d
			}
		case "ISBN_10":
			if d, err := metadata.ISBN10To13(id.Identifier); err == nil && isbn10 == "" {
				isbn10 = d
			}
		}
	}
	if isbn13 == "" {
		isbn13 = isbn10
	}
	cand.Set(metadata.GroupISBN, isbn13)
	cand.CoverURL = c.coverURL(in.ImageLinks)
	return cand, true
}

// coverPreference is largest first.
var coverPreference = []string{"extraLarge", "large", "medium", "small", "thumbnail", "smallThumbnail"}

// coverURL picks the largest imageLinks entry, upgrades http to https, drops
// the page-curl decoration and keeps it only when it is on the allowlist.
func (c *Client) coverURL(links map[string]string) string {
	for _, k := range coverPreference {
		raw := strings.TrimSpace(links[k])
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		if u.Scheme == "http" && !c.allowHTTP {
			u.Scheme = "https"
		}
		q := u.Query()
		if q.Has("edge") {
			q.Del("edge")
			u.RawQuery = q.Encode()
		}
		if c.coverAllowed(u) {
			return u.String()
		}
	}
	return ""
}

// publishedDate accepts YYYY, YYYY-MM, YYYY-MM-DD, RFC 3339 or a longer string
// starting with one of them; anything else is absent.
func publishedDate(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if d, err := metadata.ValidatePublishedDate(s); err == nil {
		return d
	}
	for _, n := range []int{10, 7, 4} {
		if len(s) > n {
			if d, err := metadata.ValidatePublishedDate(s[:n]); err == nil {
				return d
			}
		}
	}
	return ""
}

// isbnTerm normalizes a query ISBN to ISBN-13 digits, or "".
func isbnTerm(s string) string {
	if strings.TrimSpace(s) == "" {
		return ""
	}
	d, err := metadata.NormalizeISBN(strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	return d
}

// textQuery builds intitle:"…" inauthor:"…" from the title and first author.
func textQuery(q provider.Query) string {
	var parts []string
	if t := phrase(q.Title); t != "" {
		parts = append(parts, `intitle:"`+t+`"`)
	}
	for _, a := range q.Authors {
		if a = phrase(a); a != "" {
			parts = append(parts, `inauthor:"`+a+`"`)
			break
		}
	}
	return strings.Join(parts, " ")
}

// phrase removes characters that would break out of a quoted search phrase
// and collapses whitespace.
func phrase(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '"', '\\', ':':
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func cleanList(items []string, max int) []string {
	out := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		it = truncate(strings.Join(strings.Fields(it), " "), metadata.MaxListEntry)
		k := strings.ToLower(it)
		if it == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, it)
		if max > 0 && len(out) == max {
			break
		}
	}
	return out
}

// truncate trims and cuts s to at most n runes.
func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n]))
}

// StripHTML removes tags and decodes entities from a provider description.
// Block tags (p, br, div, li) become line breaks; tags are removed before
// entities are decoded, so an entity-encoded tag stays literal text.
func StripHTML(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '<' || !startsTag(s, i+1) {
			b.WriteByte(s[i])
			i++
			continue
		}
		end := tagEnd(s, i)
		if isBlockTag(s[i:end]) {
			b.WriteByte('\n')
		}
		i = end
	}
	text := html.UnescapeString(b.String())
	var lines []string
	for l := range strings.SplitSeq(text, "\n") {
		if l = strings.Join(strings.Fields(l), " "); l != "" {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

func startsTag(s string, i int) bool {
	if i >= len(s) {
		return false
	}
	c := s[i]
	return c == '/' || c == '!' || c == '?' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// tagEnd returns the index just past the tag starting at i (len(s) when
// unterminated).
func tagEnd(s string, i int) int {
	if strings.HasPrefix(s[i:], "<!--") {
		if j := strings.Index(s[i+4:], "-->"); j >= 0 {
			return i + 4 + j + 3
		}
		return len(s)
	}
	var quote byte
	for j := i + 1; j < len(s); j++ {
		ch := s[j]
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			}
		case ch == '"' || ch == '\'':
			quote = ch
		case ch == '>':
			return j + 1
		}
	}
	return len(s)
}

func isBlockTag(tag string) bool {
	name := strings.TrimLeft(strings.TrimPrefix(tag, "<"), "/")
	end := strings.IndexFunc(name, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') })
	if end >= 0 {
		name = name[:end]
	}
	switch strings.ToLower(name) {
	case "br", "p", "div", "li", "ul", "ol", "h1", "h2", "h3", "h4", "h5", "h6":
		return true
	}
	return false
}
