package format

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// EPUB extracts metadata from EPUB containers.
//
// Hand-rolled on archive/zip plus encoding/xml rather than wrapped around a
// third-party library (reverse-engineering.md §13.2): an EPUB is a zip with an
// OPF manifest, so this is more code but full control and no dead dependency.
type EPUB struct{}

// FileType implements Extractor.
func (EPUB) FileType() domain.FileType { return domain.FileTypeEPUB }

// container is META-INF/container.xml, which names the OPF package document.
type container struct {
	Rootfiles []struct {
		FullPath string `xml:"full-path,attr"`
	} `xml:"rootfiles>rootfile"`
}

// opfPackage is the OPF package document. Element names are matched without a
// namespace prefix so both the Dublin Core and OPF namespaces resolve.
type opfPackage struct {
	Metadata struct {
		Title       []string  `xml:"title"`
		Creator     []creator `xml:"creator"`
		Description string    `xml:"description"`
		Publisher   string    `xml:"publisher"`
		Date        []string  `xml:"date"`
		Identifier  []ident   `xml:"identifier"`
		Language    []string  `xml:"language"`
		Subject     []string  `xml:"subject"`
		Meta        []meta    `xml:"meta"`
	} `xml:"metadata"`
	Manifest struct {
		Items []manifestItem `xml:"item"`
	} `xml:"manifest"`
}

type creator struct {
	Name string `xml:",chardata"`
	Role string `xml:"role,attr"`
}

type ident struct {
	Value  string `xml:",chardata"`
	Scheme string `xml:"scheme,attr"`
}

type meta struct {
	Name     string `xml:"name,attr"`
	Content  string `xml:"content,attr"`
	Property string `xml:"property,attr"`
	ID       string `xml:"id,attr"`
	Refines  string `xml:"refines,attr"`
	Value    string `xml:",chardata"`
}

type manifestItem struct {
	ID         string `xml:"id,attr"`
	Href       string `xml:"href,attr"`
	MediaType  string `xml:"media-type,attr"`
	Properties string `xml:"properties,attr"`
}

// Extract implements Extractor.
func (e EPUB) Extract(ctx context.Context, r io.ReaderAt, size int64) (Metadata, error) {
	pkg, opfDir, err := e.readPackage(ctx, r, size)
	if err != nil {
		return Metadata{}, err
	}

	var m Metadata
	// DRM never blocks metadata: the OPF is unencrypted by spec, so the
	// flag is set alongside whatever the OPF yields.
	if zr, zerr := zip.NewReader(r, size); zerr == nil {
		m.DRMProtected = e.detectDRM(zr, pkg, opfDir).drm
	}
	md := pkg.Metadata

	if len(md.Title) > 0 {
		m.Title = strings.TrimSpace(md.Title[0])
	}
	// EPUB 3 records a subtitle as a title with a title-type refinement; a
	// second dc:title is the common EPUB 2 approximation.
	if len(md.Title) > 1 {
		m.Subtitle = strings.TrimSpace(md.Title[1])
	}

	for _, c := range md.Creator {
		if name := strings.TrimSpace(c.Name); name != "" {
			m.Authors = append(m.Authors, name)
		}
	}

	m.Description = strings.TrimSpace(md.Description)
	m.Publisher = strings.TrimSpace(md.Publisher)

	if len(md.Language) > 0 {
		m.Language = normalizeLanguage(md.Language[0])
	}

	for _, s := range md.Subject {
		if s = strings.TrimSpace(s); s != "" {
			m.Categories = append(m.Categories, s)
		}
	}

	for _, id := range md.Identifier {
		assignISBN(&m, id.Value)
	}

	for _, d := range md.Date {
		if t, ok := parseFlexibleDate(d); ok {
			m.PublishedAt = &t
			break
		}
	}

	applyEPUBSeries(&m, md.Meta)

	return m, nil
}

// Cover implements Extractor.
func (e EPUB) Cover(ctx context.Context, r io.ReaderAt, size int64) (Cover, error) {
	pkg, opfDir, err := e.readPackage(ctx, r, size)
	if err != nil {
		return Cover{}, err
	}

	zr, err := zip.NewReader(r, size)
	if err != nil {
		return Cover{}, fmt.Errorf("open epub: %w", err)
	}

	href, mediaType := e.findCoverItem(pkg)
	if href == "" {
		return Cover{}, ErrNoMetadata
	}

	// Manifest hrefs are relative to the OPF's own directory, not the archive
	// root — a detail that silently yields no cover when missed.
	target := resolveEPUBHref(opfDir, href)

	// An encrypted cover is ciphertext, not an image: never hand it back.
	if _, enc := e.detectDRM(zr, pkg, opfDir).encrypted[target]; enc {
		return Cover{}, ErrNoMetadata
	}
	for _, f := range zr.File {
		if path.Clean(f.Name) != target {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return Cover{}, err
		}
		defer rc.Close()

		data, err := io.ReadAll(io.LimitReader(rc, maxCoverBytes))
		if err != nil {
			return Cover{}, err
		}
		return Cover{Data: data, ContentType: mediaType}, nil
	}

	return Cover{}, ErrNoMetadata
}

// maxCoverBytes caps a cover read so a malformed or hostile archive cannot
// exhaust memory during a scan of tens of thousands of files.
const maxCoverBytes = 16 << 20

// findCoverItem resolves the cover image through the three conventions real
// files use, in order of reliability.
func (e EPUB) findCoverItem(pkg *opfPackage) (href, mediaType string) {
	// EPUB 3: the manifest item carries properties="cover-image".
	for _, item := range pkg.Manifest.Items {
		if strings.Contains(item.Properties, "cover-image") {
			return item.Href, item.MediaType
		}
	}

	// EPUB 2: <meta name="cover" content="item-id">.
	for _, mt := range pkg.Metadata.Meta {
		if mt.Name != "cover" || mt.Content == "" {
			continue
		}
		for _, item := range pkg.Manifest.Items {
			if item.ID == mt.Content {
				return item.Href, item.MediaType
			}
		}
	}

	// Last resort: an image whose id or href looks like a cover.
	for _, item := range pkg.Manifest.Items {
		if !strings.HasPrefix(item.MediaType, "image/") {
			continue
		}
		if strings.Contains(strings.ToLower(item.ID), "cover") ||
			strings.Contains(strings.ToLower(item.Href), "cover") {
			return item.Href, item.MediaType
		}
	}

	return "", ""
}

// readPackage locates and parses the OPF, returning it and its directory.
func (e EPUB) readPackage(ctx context.Context, r io.ReaderAt, size int64) (*opfPackage, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}

	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, "", fmt.Errorf("open epub: %w", err)
	}

	opfPath, err := e.findOPFPath(zr)
	if err != nil {
		return nil, "", err
	}

	for _, f := range zr.File {
		if path.Clean(f.Name) != opfPath {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, "", err
		}
		defer rc.Close()

		var pkg opfPackage
		dec := xml.NewDecoder(io.LimitReader(rc, maxXMLBytes))
		// Real EPUBs in the wild declare encodings Go does not know natively;
		// treating unknown charsets as UTF-8 recovers metadata that would
		// otherwise be lost, rather than failing the whole file.
		dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
		if err := dec.Decode(&pkg); err != nil {
			return nil, "", fmt.Errorf("parse opf: %w", err)
		}
		return &pkg, path.Dir(opfPath), nil
	}

	return nil, "", fmt.Errorf("%w: opf %s not found in archive", ErrNoMetadata, opfPath)
}

// maxXMLBytes caps manifest parsing; a legitimate OPF is kilobytes.
const maxXMLBytes = 8 << 20

// findOPFPath reads META-INF/container.xml, falling back to a scan for any
// .opf when the container is missing or unparseable — which happens in
// hand-assembled files.
func (e EPUB) findOPFPath(zr *zip.Reader) (string, error) {
	for _, f := range zr.File {
		if path.Clean(f.Name) != "META-INF/container.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			break
		}
		var c container
		err = xml.NewDecoder(io.LimitReader(rc, maxXMLBytes)).Decode(&c)
		rc.Close()
		if err == nil && len(c.Rootfiles) > 0 && c.Rootfiles[0].FullPath != "" {
			return path.Clean(c.Rootfiles[0].FullPath), nil
		}
		break
	}

	for _, f := range zr.File {
		if strings.HasSuffix(strings.ToLower(f.Name), ".opf") {
			return path.Clean(f.Name), nil
		}
	}
	return "", fmt.Errorf("%w: no opf package document", ErrNoMetadata)
}

// assignISBN records an identifier as ISBN-10 or ISBN-13 by its digit count,
// ignoring the scheme attribute, which real files fill in inconsistently.
func assignISBN(m *Metadata, raw string) {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' || r == 'X' || r == 'x' {
			return r
		}
		return -1
	}, strings.TrimSpace(raw))

	switch len(digits) {
	case 10:
		if m.ISBN10 == "" {
			m.ISBN10 = strings.ToUpper(digits)
		}
	case 13:
		if m.ISBN13 == "" {
			m.ISBN13 = digits
		}
	}
}

// normalizeLanguage reduces a BCP-47 tag to its primary subtag, so "en-GB" and
// "en" filter together.
func normalizeLanguage(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	if primary, _, found := strings.Cut(s, "-"); found {
		return primary
	}
	return s
}

// parseFlexibleDate accepts the several shapes real metadata uses.
func parseFlexibleDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{
		time.RFC3339, "2006-01-02T15:04:05Z", "2006-01-02", "2006-01", "2006",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

// encryptionXML is META-INF/encryption.xml (OCF section on encryption). Only the
// algorithm and the target URI of each EncryptedData are needed.
type encryptionXML struct {
	Entries []struct {
		Method struct {
			Algorithm string `xml:"Algorithm,attr"`
		} `xml:"EncryptionMethod"`
		Cipher struct {
			Ref struct {
				URI string `xml:"URI,attr"`
			} `xml:"CipherReference"`
		} `xml:"CipherData"`
	} `xml:"EncryptedData"`
}

// Font obfuscation algorithms (IDPF and Adobe) only scramble the first bytes
// of an embedded font to bind it to the publication; they are not DRM.
const (
	algIDPFFontObfuscation  = "http://www.idpf.org/2008/embedding"
	algAdobeFontObfuscation = "http://ns.adobe.com/pdf/enc#RC"
)

// drmResult is the outcome of inspecting an EPUB's encryption signals.
type drmResult struct {
	drm bool
	// encrypted holds archive-root paths of every resource named by
	// encryption.xml, so callers can avoid reading ciphertext as media.
	encrypted map[string]struct{}
}

// resolveEPUBHref resolves a manifest href or CipherReference URI to a cleaned
// archive-root path. dir is "" or "." for archive-root-relative URIs.
func resolveEPUBHref(dir, href string) string {
	if u, err := url.PathUnescape(href); err == nil {
		href = u
	}
	if i := strings.IndexAny(href, "#?"); i >= 0 {
		href = href[:i]
	}
	return path.Clean(path.Join(dir, href))
}

func isFontMediaType(mt string) bool {
	mt = strings.ToLower(strings.TrimSpace(mt))
	return strings.HasPrefix(mt, "font/") ||
		strings.HasPrefix(mt, "application/font-") ||
		strings.HasPrefix(mt, "application/x-font-") ||
		mt == "application/vnd.ms-opentype"
}

func isFontExt(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".otf", ".ttf", ".woff", ".woff2":
		return true
	}
	return false
}

// detectDRM reports whether the EPUB is DRM-protected. Rules (conservative):
//   - META-INF/rights.xml (Adobe ADEPT) means DRM.
//   - Any EncryptedData with a non-obfuscation algorithm whose target is not
//     a font (manifest media-type first, file extension as fallback) means DRM.
//   - Font obfuscation, and fonts under any algorithm, are not DRM.
//   - A malformed or oversized encryption.xml is "unknown", i.e. not DRM, so
//     that metadata stays visible.
func (e EPUB) detectDRM(zr *zip.Reader, pkg *opfPackage, opfDir string) drmResult {
	res := drmResult{encrypted: map[string]struct{}{}}

	var encFile *zip.File
	for _, f := range zr.File {
		switch strings.ToLower(path.Clean(f.Name)) {
		case "meta-inf/rights.xml":
			res.drm = true
		case "meta-inf/encryption.xml":
			encFile = f
		}
	}
	if encFile == nil {
		return res
	}

	rc, err := encFile.Open()
	if err != nil {
		return res
	}
	defer rc.Close()

	var enc encryptionXML
	// A file over the cap is cut mid-document and fails to parse, which is
	// handled as malformed below.
	dec := xml.NewDecoder(io.LimitReader(rc, maxXMLBytes))
	dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	if err := dec.Decode(&enc); err != nil {
		return res
	}

	mediaTypes := make(map[string]string, len(pkg.Manifest.Items))
	for _, item := range pkg.Manifest.Items {
		mediaTypes[resolveEPUBHref(opfDir, item.Href)] = item.MediaType
	}

	for _, ent := range enc.Entries {
		if ent.Cipher.Ref.URI == "" {
			continue
		}
		target := resolveEPUBHref("", ent.Cipher.Ref.URI)
		res.encrypted[target] = struct{}{}

		if ent.Method.Algorithm == algIDPFFontObfuscation || ent.Method.Algorithm == algAdobeFontObfuscation {
			continue
		}
		var font bool
		if mt, ok := mediaTypes[target]; ok && mt != "" {
			font = isFontMediaType(mt)
		} else {
			font = isFontExt(target)
		}
		if !font {
			res.drm = true
		}
	}
	return res
}

// applyEPUBSeries fills the series from the Calibre metas when present
// (calibre:series wins outright, including its own index), otherwise from the
// EPUB 3 belongs-to-collection / group-position pair (FR-033).
func applyEPUBSeries(m *Metadata, metas []meta) {
	for _, mt := range metas {
		switch mt.Name {
		case "calibre:series":
			if name := strings.TrimSpace(mt.Content); name != "" {
				m.SeriesName = name
			}
		case "calibre:series_index":
			if n, err := strconv.ParseFloat(strings.TrimSpace(mt.Content), 64); err == nil {
				m.SeriesNumber = &n
			}
		}
	}
	if m.SeriesName != "" {
		return
	}

	// Collection type refinements, keyed by the collection's id.
	types := map[string]string{}
	for _, mt := range metas {
		if mt.Property == "collection-type" && strings.HasPrefix(mt.Refines, "#") {
			types[mt.Refines[1:]] = strings.ToLower(strings.TrimSpace(mt.Value))
		}
	}

	// First top-level series collection. A collection refining another one is
	// a sub-collection and is skipped; an explicit non-series type (e.g. "set")
	// is not a series. An untyped collection is accepted, as before.
	var chosen *meta
	for i := range metas {
		mt := &metas[i]
		if mt.Property != "belongs-to-collection" || mt.Refines != "" {
			continue
		}
		if strings.TrimSpace(mt.Value) == "" {
			continue
		}
		if t, ok := types[mt.ID]; mt.ID != "" && ok && t != "series" {
			continue
		}
		chosen = mt
		break
	}
	if chosen == nil {
		return
	}
	m.SeriesName = strings.TrimSpace(chosen.Value)

	// The index refines the chosen collection; an unrefined group-position is
	// accepted too (single-collection files), a position refining another id
	// is not.
	for _, mt := range metas {
		if mt.Property != "group-position" {
			continue
		}
		if mt.Refines != "" {
			if chosen.ID == "" || mt.Refines != "#"+chosen.ID {
				continue
			}
		}
		if n, err := strconv.ParseFloat(strings.TrimSpace(mt.Value), 64); err == nil {
			m.SeriesNumber = &n
			return
		}
	}
}
