// Package openlibrary is the Open Library metadata adapter (FR-016, A18).
//
// It reads four JSON endpoints of the configured base URL:
//
//	/isbn/{isbn}.json    exact edition by ISBN (Open Library answers 302 to /books/{id}.json)
//	/search.json         title/author search (work-level documents)
//	/books/{id}.json     one edition (external id OL…M)
//	/works/{id}.json     one work (external id OL…W)
//
// plus /authors/{id}.json to turn author keys into names (at most
// maxAuthorLookups per record), and streams covers from the configured covers
// base URL. Every external id is checked against the Open Library key format
// and url.PathEscape'd before it enters a request path.
//
// The adapter returns plain errors (provider.CheckStatus, provider.ErrNotFound);
// provider.Guarded supplies the rate limit, timeout and breaker.
package openlibrary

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
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/language"

	"github.com/bookshop-app/bookshop/internal/metadata"
	"github.com/bookshop-app/bookshop/internal/metadata/provider"
)

// Default base URLs; they equal config.DefaultOpenLibraryBaseURL and
// config.DefaultOpenLibraryCoversBaseURL (A40).
const (
	DefaultBaseURL       = "https://openlibrary.org"
	DefaultCoversBaseURL = "https://covers.openlibrary.org"
)

// Limits.
const (
	// MaxCategories caps subjects mapped to categories (A18).
	MaxCategories = 10
	// MaxCoverBytes is the largest cover body FetchCover streams.
	MaxCoverBytes = 10 << 20
	// maxJSONBytes bounds one API response body.
	maxJSONBytes = 4 << 20
	// maxAuthorLookups bounds /authors calls per record (politeness).
	maxAuthorLookups = 3
	// maxRedirects bounds API and cover redirect chains.
	maxRedirects = 5
)

var (
	// ErrInvalidID is returned for an external id that is not an Open Library
	// edition (OL…M) or work (OL…W) key. It wraps provider.ErrNotFound: no
	// such record can exist, and no request is made.
	ErrInvalidID = fmt.Errorf("openlibrary: invalid external id: %w", provider.ErrNotFound)
	// ErrCoverRefused is returned when a cover URL (or a redirect) is not
	// https or leaves the cover host allowlist.
	ErrCoverRefused = errors.New("openlibrary: cover url refused")
	// ErrCoverTooLarge is returned when a cover body exceeds MaxCoverBytes.
	ErrCoverTooLarge = errors.New("openlibrary: cover exceeds size limit")
	// errBadRedirect is returned when an API redirect leaves the base host.
	errBadRedirect = errors.New("openlibrary: redirect leaves the api host")
)

// idPattern is the Open Library key format for editions and works: "OL", a
// decimal number without a leading zero, and the type letter.
var idPattern = regexp.MustCompile(`^OL[1-9][0-9]{0,11}[MW]$`)

// authorPattern is the Open Library author key format.
var authorPattern = regexp.MustCompile(`^OL[1-9][0-9]{0,11}A$`)

// ValidID reports whether id is an edition (OL…M) or work (OL…W) key.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// Options are the config-driven base URLs (config.OpenLibraryBaseURL,
// config.OpenLibraryCoversBaseURL). Empty values select the defaults.
type Options struct {
	BaseURL       string
	CoversBaseURL string
}

// NewFactory returns the provider.Factory T028 registers under
// provider.OpenLibrary. Open Library takes no API key.
func NewFactory(o Options) provider.Factory {
	return func(_ provider.ProviderSettings, hc *http.Client) (provider.Provider, error) {
		return New(o, hc)
	}
}

// Adapter implements provider.Provider for Open Library. It is safe for
// concurrent use.
type Adapter struct {
	base   *url.URL // API base, no trailing slash in Path
	covers *url.URL // cover base, no trailing slash in Path
	api    *http.Client
	cover  *http.Client
	// coverHosts is the cover host allowlist (host[:port], lower case).
	coverHosts map[string]bool
	// coverSuffixes are allowed host suffixes (archive.org storage nodes).
	coverSuffixes []string
}

var _ provider.Provider = (*Adapter)(nil)

// New builds an adapter over hc (nil means http.DefaultClient's settings).
func New(o Options, hc *http.Client) (*Adapter, error) {
	if o.BaseURL == "" {
		o.BaseURL = DefaultBaseURL
	}
	if o.CoversBaseURL == "" {
		o.CoversBaseURL = DefaultCoversBaseURL
	}
	base, err := parseBase(o.BaseURL)
	if err != nil {
		return nil, fmt.Errorf("openlibrary: base url: %w", err)
	}
	covers, err := parseBase(o.CoversBaseURL)
	if err != nil {
		return nil, fmt.Errorf("openlibrary: covers base url: %w", err)
	}
	if hc == nil {
		hc = &http.Client{}
	}
	a := &Adapter{
		base:       base,
		covers:     covers,
		coverHosts: map[string]bool{strings.ToLower(covers.Host): true},
	}
	// The real cover host answers with a redirect to Internet Archive
	// storage (archive.org, then ia*.us.archive.org). Those hosts are allowed
	// only when the configured covers host is the real one.
	if strings.EqualFold(covers.Hostname(), "covers.openlibrary.org") {
		a.coverHosts["archive.org"] = true
		a.coverSuffixes = []string{".us.archive.org"}
	}
	api := *hc
	api.CheckRedirect = a.checkAPIRedirect
	a.api = &api
	cov := *hc
	cov.CheckRedirect = a.checkCoverRedirect
	a.cover = &cov
	return a, nil
}

func parseBase(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil {
		return nil, err
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%q is not an absolute http(s) base url", raw)
	}
	return u, nil
}

// ID implements provider.Provider.
func (a *Adapter) ID() string { return provider.OpenLibrary }

// ---- requests ---------------------------------------------------------------

// endpoint joins an already escaped path (and query) onto the API base.
func (a *Adapter) endpoint(escapedPath string, q url.Values) string {
	out := a.base.String() + escapedPath
	if q != nil {
		out += "?" + q.Encode()
	}
	return out
}

func (a *Adapter) checkAPIRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errBadRedirect
	}
	if req.URL.Scheme != a.base.Scheme || !strings.EqualFold(req.URL.Host, a.base.Host) {
		return errBadRedirect
	}
	return nil
}

// getJSON fetches an API URL into v. 404/410 is provider.ErrNotFound.
func (a *Adapter) getJSON(ctx context.Context, rawURL string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := a.api.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if err := provider.CheckStatus(resp); err != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxJSONBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxJSONBytes {
		return errors.New("openlibrary: response too large")
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("openlibrary: malformed response: %w", err)
	}
	return nil
}

// ---- wire types ---------------------------------------------------------------

type keyRef struct {
	Key string `json:"key"`
}

// text is an Open Library text field: a plain string or
// {"type":"/type/text","value":"…"}. Any other shape decodes as empty.
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = text(s)
		return nil
	}
	var o struct {
		Value string `json:"value"`
	}
	if json.Unmarshal(b, &o) == nil {
		*t = text(o.Value)
	}
	return nil
}

// strList keeps only the string entries of a JSON array (or a lone string).
type strList []string

func (l *strList) UnmarshalJSON(b []byte) error {
	var raw []json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		var s string
		if json.Unmarshal(b, &s) == nil {
			*l = strList{s}
		}
		return nil
	}
	out := make(strList, 0, len(raw))
	for _, r := range raw {
		var s string
		if json.Unmarshal(r, &s) == nil {
			out = append(out, s)
		}
	}
	*l = out
	return nil
}

// intList keeps only the integer entries of a JSON array.
type intList []int64

func (l *intList) UnmarshalJSON(b []byte) error {
	var raw []json.RawMessage
	if json.Unmarshal(b, &raw) != nil {
		return nil
	}
	out := make(intList, 0, len(raw))
	for _, r := range raw {
		var n int64
		if json.Unmarshal(r, &n) == nil {
			out = append(out, n)
		}
	}
	*l = out
	return nil
}

// lenientInt decodes a JSON number or numeric string; anything else is 0.
type lenientInt int64

func (n *lenientInt) UnmarshalJSON(b []byte) error {
	var i int64
	if json.Unmarshal(b, &i) == nil {
		*n = lenientInt(i)
		return nil
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		if i, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			*n = lenientInt(i)
		}
	}
	return nil
}

type record struct {
	Key           string     `json:"key"`
	Type          keyRef     `json:"type"`
	Location      string     `json:"location"` // /type/redirect target
	Title         string     `json:"title"`
	Subtitle      string     `json:"subtitle"`
	Description   text       `json:"description"`
	Publishers    strList    `json:"publishers"`
	PublishDate   string     `json:"publish_date"`
	FirstPublish  string     `json:"first_publish_date"`
	Series        strList    `json:"series"`
	ISBN13        strList    `json:"isbn_13"`
	ISBN10        strList    `json:"isbn_10"`
	NumberOfPages lenientInt `json:"number_of_pages"`
	Languages     []keyRef   `json:"languages"`
	Subjects      strList    `json:"subjects"`
	Covers        intList    `json:"covers"`
	Works         []keyRef   `json:"works"`
	// Editions list authors as {"key":…}; works as {"author":{"key":…}}.
	Authors []struct {
		Key    string `json:"key"`
		Author keyRef `json:"author"`
	} `json:"authors"`
}

func (r *record) authorKeys() []string {
	var out []string
	for _, a := range r.Authors {
		k := a.Key
		if k == "" {
			k = a.Author.Key
		}
		if k != "" {
			out = append(out, k)
		}
	}
	return out
}

type author struct {
	Name         string `json:"name"`
	PersonalName string `json:"personal_name"`
}

type searchResponse struct {
	Docs []searchDoc `json:"docs"`
}

type searchDoc struct {
	Key              string     `json:"key"`
	Title            string     `json:"title"`
	Subtitle         string     `json:"subtitle"`
	AuthorName       strList    `json:"author_name"`
	FirstPublishYear lenientInt `json:"first_publish_year"`
	Language         strList    `json:"language"`
	Subject          strList    `json:"subject"`
	Pages            lenientInt `json:"number_of_pages_median"`
	CoverI           lenientInt `json:"cover_i"`
}

// searchFields is the fields= projection sent with every search.
const searchFields = "key,title,subtitle,author_name,first_publish_year,language,subject,number_of_pages_median,cover_i"

// ---- Provider -----------------------------------------------------------------

// Search implements provider.Provider. With an ISBN it reads the exact
// edition first; when Open Library has no such ISBN (or none was given) it
// runs a title/author search. A limit <= 0 or above provider.MaxCandidates is
// treated as provider.MaxCandidates.
func (a *Adapter) Search(ctx context.Context, q provider.Query, limit int) ([]provider.Candidate, error) {
	if limit <= 0 || limit > provider.MaxCandidates {
		limit = provider.MaxCandidates
	}
	if isbn, err := metadata.NormalizeISBN(q.ISBN); q.ISBN != "" && err == nil {
		c, err := a.fetchPath(ctx, "/isbn/"+url.PathEscape(isbn)+".json", 0)
		switch {
		case err == nil:
			return []provider.Candidate{c}, nil
		case !errors.Is(err, provider.ErrNotFound):
			return nil, err
		}
	}
	title := collapseSpace(q.Title)
	if title == "" {
		return []provider.Candidate{}, nil
	}
	v := url.Values{}
	v.Set("title", title)
	if names := joinNonBlank(q.Authors); names != "" {
		v.Set("author", names)
	}
	if lang := queryLanguage(q.Language); lang != "" {
		v.Set("lang", lang)
	}
	v.Set("fields", searchFields)
	v.Set("limit", strconv.Itoa(limit))
	var sr searchResponse
	if err := a.getJSON(ctx, a.endpoint("/search.json", v), &sr); err != nil {
		if errors.Is(err, provider.ErrNotFound) {
			return []provider.Candidate{}, nil
		}
		return nil, err
	}
	out := make([]provider.Candidate, 0, min(limit, len(sr.Docs)))
	for _, d := range sr.Docs {
		if len(out) == limit {
			break
		}
		if c, ok := a.fromSearchDoc(d); ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// Fetch implements provider.Provider for edition (OL…M) and work (OL…W) ids.
func (a *Adapter) Fetch(ctx context.Context, externalID string) (provider.Candidate, error) {
	p, err := recordPath(externalID)
	if err != nil {
		return provider.Candidate{}, err
	}
	return a.fetchPath(ctx, p, 0)
}

// recordPath validates id and returns its escaped request path.
func recordPath(id string) (string, error) {
	if !ValidID(id) {
		return "", ErrInvalidID
	}
	kind := "/books/"
	if strings.HasSuffix(id, "W") {
		kind = "/works/"
	}
	return kind + url.PathEscape(id) + ".json", nil
}

// fetchPath reads one edition or work record (following at most one
// /type/redirect record), its work and its authors, and maps them.
func (a *Adapter) fetchPath(ctx context.Context, escapedPath string, depth int) (provider.Candidate, error) {
	var rec record
	if err := a.getJSON(ctx, a.endpoint(escapedPath, nil), &rec); err != nil {
		return provider.Candidate{}, err
	}
	switch rec.Type.Key {
	case "/type/redirect":
		id := keyID(rec.Location)
		if depth > 0 || !ValidID(id) {
			return provider.Candidate{}, provider.ErrNotFound
		}
		p, _ := recordPath(id)
		return a.fetchPath(ctx, p, depth+1)
	case "/type/delete":
		return provider.Candidate{}, provider.ErrNotFound
	}
	id := keyID(rec.Key)
	if !ValidID(id) {
		return provider.Candidate{}, fmt.Errorf("openlibrary: record key %q is not an edition or work key", rec.Key)
	}

	edition, work := &rec, (*record)(nil)
	if strings.HasSuffix(id, "W") {
		edition, work = nil, &rec
	} else if len(rec.Works) > 0 {
		if wid := keyID(rec.Works[0].Key); strings.HasSuffix(wid, "W") && ValidID(wid) {
			p, _ := recordPath(wid)
			var w record
			switch err := a.getJSON(ctx, a.endpoint(p, nil), &w); {
			case err == nil:
				work = &w
			case !errors.Is(err, provider.ErrNotFound):
				return provider.Candidate{}, err
			}
		}
	}

	keys := rec.authorKeys()
	if len(keys) == 0 && work != nil {
		keys = work.authorKeys()
	}
	names, err := a.authorNames(ctx, keys)
	if err != nil {
		return provider.Candidate{}, err
	}
	return a.fromRecords(id, edition, work, names), nil
}

// authorNames resolves up to maxAuthorLookups author keys. A missing author
// is skipped.
func (a *Adapter) authorNames(ctx context.Context, keys []string) ([]string, error) {
	var names []string
	n := 0
	for _, k := range keys {
		id := keyID(k)
		if !authorPattern.MatchString(id) {
			continue
		}
		if n == maxAuthorLookups {
			break
		}
		n++
		var au author
		err := a.getJSON(ctx, a.endpoint("/authors/"+url.PathEscape(id)+".json", nil), &au)
		if errors.Is(err, provider.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		name := strings.TrimSpace(au.Name)
		if name == "" {
			name = strings.TrimSpace(au.PersonalName)
		}
		names = append(names, name)
	}
	return names, nil
}

// keyID returns the last path segment of an Open Library key
// ("/books/OL1M" -> "OL1M").
func keyID(key string) string {
	key = strings.TrimSpace(key)
	if i := strings.LastIndexByte(key, '/'); i >= 0 {
		return key[i+1:]
	}
	return key
}

// ---- mapping ------------------------------------------------------------------

func (a *Adapter) fromRecords(id string, ed, work *record, authors []string) provider.Candidate {
	c := provider.NewCandidate(provider.OpenLibrary, id)
	pick := func(f func(*record) string) string {
		for _, r := range []*record{ed, work} {
			if r != nil {
				if s := strings.TrimSpace(f(r)); s != "" {
					return s
				}
			}
		}
		return ""
	}
	setText(&c, metadata.GroupTitle, pick(func(r *record) string { return r.Title }), metadata.MaxTitle)
	setText(&c, metadata.GroupSubtitle, pick(func(r *record) string { return r.Subtitle }), metadata.MaxShortText)
	setList(&c, metadata.GroupAuthors, authors, 0)
	if d := cleanDescription(pick(func(r *record) string { return string(r.Description) })); d != "" {
		c.Set(metadata.GroupDescription, d)
	}
	if ed != nil {
		if len(ed.Publishers) > 0 {
			setText(&c, metadata.GroupPublisher, ed.Publishers[0], metadata.MaxShortText)
		}
		if s, ok := parseSeries(ed.Series); ok {
			c.Values[metadata.GroupSeries] = s
		}
		if isbn := firstISBN(ed.ISBN13, ed.ISBN10); isbn != "" {
			c.Set(metadata.GroupISBN, isbn)
		}
		if ed.NumberOfPages > 0 {
			c.Set(metadata.GroupPageCount, strconv.FormatInt(int64(ed.NumberOfPages), 10))
		}
		for _, l := range ed.Languages {
			if tag := marcLanguage(keyID(l.Key)); tag != "" {
				c.Set(metadata.GroupLanguage, tag)
				break
			}
		}
	}
	date := ""
	if ed != nil {
		date = ParseDate(ed.PublishDate)
	}
	if date == "" && work != nil {
		date = ParseDate(work.FirstPublish)
	}
	c.Set(metadata.GroupPublishedDate, date)

	// A18: subjects become categories; the work carries the curated list.
	subjects := []string(nil)
	if work != nil {
		subjects = work.Subjects
	}
	if len(subjects) == 0 && ed != nil {
		subjects = ed.Subjects
	}
	setList(&c, metadata.GroupCategories, subjects, MaxCategories)

	var cover int64
	for _, r := range []*record{ed, work} {
		if r != nil && cover == 0 {
			cover = firstPositive(r.Covers)
		}
	}
	a.setCover(&c, cover)
	return c
}

func (a *Adapter) fromSearchDoc(d searchDoc) (provider.Candidate, bool) {
	id := keyID(d.Key)
	if !ValidID(id) {
		return provider.Candidate{}, false
	}
	c := provider.NewCandidate(provider.OpenLibrary, id)
	setText(&c, metadata.GroupTitle, d.Title, metadata.MaxTitle)
	setText(&c, metadata.GroupSubtitle, d.Subtitle, metadata.MaxShortText)
	setList(&c, metadata.GroupAuthors, d.AuthorName, 0)
	if d.FirstPublishYear > 0 {
		c.Set(metadata.GroupPublishedDate, ParseDate(strconv.FormatInt(int64(d.FirstPublishYear), 10)))
	}
	if d.Pages > 0 {
		c.Set(metadata.GroupPageCount, strconv.FormatInt(int64(d.Pages), 10))
	}
	// A work aggregates every edition; only an unambiguous language is kept.
	if len(d.Language) == 1 {
		c.Set(metadata.GroupLanguage, marcLanguage(d.Language[0]))
	}
	setList(&c, metadata.GroupCategories, d.Subject, MaxCategories)
	a.setCover(&c, int64(d.CoverI))
	return c, true
}

// setCover records the cover URL for a positive Open Library cover id.
func (a *Adapter) setCover(c *provider.Candidate, id int64) {
	if id <= 0 {
		return
	}
	c.CoverURL = a.covers.String() + "/b/id/" + strconv.FormatInt(id, 10) + "-L.jpg"
	c.Set(metadata.GroupCover, c.CoverURL)
}

// setText stores s when it validates (trimmed, within max runes).
func setText(c *provider.Candidate, g metadata.Group, s string, max int) {
	s = collapseSpace(s)
	if s == "" || utf8.RuneCountInString(s) > max {
		return
	}
	c.Set(g, s)
}

// setList stores the de-duplicated (case-insensitive) entries of items that
// fit metadata.MaxListEntry, keeping at most limit when limit > 0.
func setList(c *provider.Candidate, g metadata.Group, items []string, limit int) {
	seen := map[string]bool{}
	var out []string
	for _, it := range items {
		it = collapseSpace(it)
		k := strings.ToLower(it)
		if it == "" || seen[k] || utf8.RuneCountInString(it) > metadata.MaxListEntry {
			continue
		}
		seen[k] = true
		out = append(out, it)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	c.SetList(g, out)
}

func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

func joinNonBlank(items []string) string {
	var out []string
	for _, s := range items {
		if s = collapseSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

func firstPositive(ids []int64) int64 {
	for _, id := range ids {
		if id > 0 {
			return id
		}
	}
	return 0
}

// firstISBN returns the first valid ISBN as ISBN-13, preferring isbn_13.
func firstISBN(lists ...[]string) string {
	for _, l := range lists {
		for _, s := range l {
			if n, err := metadata.NormalizeISBN(strings.TrimSpace(s)); err == nil {
				return n
			}
		}
	}
	return ""
}

// ---- description ----------------------------------------------------------------

var (
	reScript = regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*?</(script|style)\s*>`)
	reBreak  = regexp.MustCompile(`(?i)<\s*(br\s*/?|/p|/div|/li|/h[1-6])\s*>`)
	reBlank  = regexp.MustCompile(`\n{3,}`)
)

// cleanDescription drops script/style elements, strips HTML tags, decodes entities, normalises line
// breaks and whitespace, and truncates to metadata.MaxDescription runes.
func cleanDescription(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = reScript.ReplaceAllString(s, "")
	s = reBreak.ReplaceAllString(s, "\n")
	s = html.UnescapeString(stripTags(s))
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = collapseSpace(l)
	}
	s = strings.TrimSpace(reBlank.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
	if utf8.RuneCountInString(s) > metadata.MaxDescription {
		r := []rune(s)
		s = strings.TrimSpace(string(r[:metadata.MaxDescription]))
	}
	return s
}

// stripTags removes HTML tags and comments. Entities are decoded afterwards,
// so an entity-encoded tag stays literal text.
func stripTags(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '<' || i+1 >= len(s) || !isTagStart(s[i+1]) {
			b.WriteByte(s[i])
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			j := strings.Index(s[i+4:], "-->")
			if j < 0 {
				break
			}
			i += 4 + j + 3
			continue
		}
		j := strings.IndexByte(s[i:], '>')
		if j < 0 {
			break
		}
		i += j + 1
	}
	return b.String()
}

func isTagStart(c byte) bool {
	return c == '/' || c == '!' || c == '?' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// ---- published date ----------------------------------------------------------

var (
	reYear     = regexp.MustCompile(`(?:^|[^0-9])(1[0-9]{3}|2[0-9]{3})(?:[^0-9]|$)`)
	dateLayout = []string{
		"2006-01-02", "2006-01", "2006/01/02", "2006/1/2",
		"January 2, 2006", "January 2 2006", "Jan 2, 2006", "Jan 2 2006", "Jan. 2, 2006",
		"2 January 2006", "2 Jan 2006", "January, 2006", "January 2006", "Jan 2006", "Jan. 2006",
	}
)

// ParseDate leniently maps an Open Library date ("October 1, 1988",
// "Oct 1988", "1988", "c1988", "[1988?]", "1988-10-01") to the canonical
// YYYY-MM-DD of metadata.ValidatePublishedDate. The precision found is kept
// (a year alone becomes YYYY-01-01). An unparseable date yields "".
func ParseDate(s string) string {
	s = collapseSpace(strings.Trim(s, " []?.©"))
	if s == "" {
		return ""
	}
	for _, l := range dateLayout {
		if t, err := time.Parse(l, s); err == nil {
			return t.Format(time.DateOnly)
		}
	}
	if m := reYear.FindStringSubmatch(s); m != nil {
		out, err := metadata.ValidatePublishedDate(m[1])
		if err == nil {
			return out
		}
	}
	return ""
}

// ---- series ------------------------------------------------------------------

// reSeries splits "Discworld #1", "Discworld ; 3", "Discworld -- 1",
// "Discworld, no. 2", "Discworld vol. 4", "Discworld (Book 5)" into name and
// number.
var reSeries = regexp.MustCompile(`(?i)^(.*?)[\s,;:(]*(?:#|--|;|,|\bno\.?|\bnumber|\bvol\.?|\bvolume|\bbook|\bbd\.?|\bt\.)\s*#?\s*([0-9]+(?:\.[0-9]+)?)\s*\)?$`)

// parseSeries maps the first usable edition series entry to the A53 value.
func parseSeries(entries []string) (metadata.Value, bool) {
	for _, e := range entries {
		e = collapseSpace(e)
		if e == "" {
			continue
		}
		s := metadata.Series{Name: e}
		if m := reSeries.FindStringSubmatch(e); m != nil && strings.TrimSpace(m[1]) != "" {
			if n, err := strconv.ParseFloat(m[2], 64); err == nil {
				s.Name = strings.TrimSpace(m[1])
				s.Number = &n
			}
		}
		parsed, err := metadata.ParseSeries(s.Value().Str)
		if err != nil {
			continue
		}
		return parsed.Value(), true
	}
	return metadata.Value{}, false
}

// ---- language ----------------------------------------------------------------

// marcB maps MARC/ISO 639-2 bibliographic codes that differ from the
// terminology codes x/text/language understands.
var marcB = map[string]string{
	"alb": "sq", "arm": "hy", "baq": "eu", "bur": "my", "chi": "zh", "cze": "cs",
	"dut": "nl", "fre": "fr", "geo": "ka", "ger": "de", "gre": "el", "ice": "is",
	"mac": "mk", "mao": "mi", "may": "ms", "per": "fa", "rum": "ro", "scc": "sr",
	"scr": "hr", "slo": "sk", "tib": "bo", "wel": "cy",
}

// marcLanguage maps an Open Library language code (MARC, e.g. "eng") to a
// BCP-47 tag; codes for "no linguistic content", "multiple" and unknown
// languages yield "".
func marcLanguage(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	switch code {
	case "", "mul", "und", "zxx", "mis":
		return ""
	}
	if t, ok := marcB[code]; ok {
		code = t
	}
	b, err := language.ParseBase(code)
	if err != nil {
		return ""
	}
	tag, err := metadata.ValidateLanguage(b.String())
	if err != nil || tag == "und" {
		return ""
	}
	return tag
}

// queryLanguage returns the two-letter primary subtag of a BCP-47 tag for
// the search "lang" preference, or "".
func queryLanguage(s string) string {
	tag, err := language.Parse(strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	b, _ := tag.Base()
	if v := b.String(); len(v) == 2 {
		return v
	}
	return ""
}

// ---- covers ------------------------------------------------------------------

// FetchCover implements provider.Provider. It refuses a URL that is not on
// the cover allowlist (the configured covers host, plus Internet Archive
// storage when that host is covers.openlibrary.org), that is not https
// (plain http only when the configured covers base is itself http, the test
// override), any redirect leaving the allowlist, and bodies over
// MaxCoverBytes.
func (a *Adapter) FetchCover(ctx context.Context, c provider.Candidate) (io.ReadCloser, error) {
	if c.Provider != "" && c.Provider != provider.OpenLibrary {
		return nil, ErrCoverRefused
	}
	u, err := url.Parse(c.CoverURL)
	if err != nil || c.CoverURL == "" || !a.coverAllowed(u) {
		return nil, ErrCoverRefused
	}
	// The first hop must stay under the configured covers path.
	if p := a.covers.Path; p != "" && !strings.HasPrefix(u.Path, p+"/") {
		return nil, ErrCoverRefused
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, ErrCoverRefused
	}
	req.Header.Set("Accept", "image/*")
	resp, err := a.cover.Do(req)
	if err != nil {
		if errors.Is(err, ErrCoverRefused) {
			return nil, ErrCoverRefused
		}
		return nil, err
	}
	if err := provider.CheckStatus(resp); err != nil {
		resp.Body.Close()
		return nil, err
	}
	if resp.ContentLength > MaxCoverBytes {
		resp.Body.Close()
		return nil, ErrCoverTooLarge
	}
	return &capped{rc: resp.Body, left: MaxCoverBytes}, nil
}

func (a *Adapter) checkCoverRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects || !a.coverAllowed(req.URL) {
		return ErrCoverRefused
	}
	return nil
}

// coverAllowed checks scheme, userinfo and host against the allowlist.
func (a *Adapter) coverAllowed(u *url.URL) bool {
	if u == nil || u.User != nil || u.Host == "" {
		return false
	}
	switch u.Scheme {
	case "https":
	case "http":
		if a.covers.Scheme != "http" {
			return false
		}
	default:
		return false
	}
	host := strings.ToLower(u.Host)
	if a.coverHosts[host] {
		return true
	}
	if u.Port() != "" {
		return false
	}
	for _, s := range a.coverSuffixes {
		if strings.HasSuffix(host, s) && len(host) > len(s) {
			return true
		}
	}
	return false
}

// capped streams at most left bytes and fails with ErrCoverTooLarge when the
// body holds more.
type capped struct {
	rc   io.ReadCloser
	left int64
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		// Probe for one more byte: EOF means the body was exactly the limit.
		var one [1]byte
		n, err := c.rc.Read(one[:])
		if n > 0 {
			return 0, ErrCoverTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.rc.Read(p)
	c.left -= int64(n)
	return n, err
}

func (c *capped) Close() error { return c.rc.Close() }
