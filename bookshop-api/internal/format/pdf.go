package format

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/metadata"
)

// PDF extracts metadata and page counts from PDF documents.
//
// pdfcpu is pure Go and Apache-2 licensed (reverse-engineering.md §13.2), so
// metadata and page count need no subprocess and the build stays
// CGO_ENABLED=0.
//
// Page RASTERIZATION is a different matter and is deferred: no pure-Go
// rasterizer exists, so serving page images will subprocess pdftoppm from
// poppler-utils, which also isolates crashes on malformed PDFs. The runtime
// image already carries it.
type PDF struct{}

// FileType implements Extractor.
func (PDF) FileType() domain.FileType { return domain.FileTypePDF }

// Extract implements Extractor.
func (p PDF) Extract(ctx context.Context, r io.ReaderAt, size int64) (Metadata, error) {
	if err := ctx.Err(); err != nil {
		return Metadata{}, err
	}

	rs := io.NewSectionReader(r, 0, size)

	conf := model.NewDefaultConfiguration()
	// Relaxed validation tolerates the common spec deviations in real files.
	conf.ValidationMode = model.ValidationRelaxed

	pdfCtx, err := api.ReadValidateAndOptimize(ctx, rs, conf, nil)
	if err != nil {
		// A PDF that needs a password is readable but yields nothing: that is
		// the only case mapped to ErrNoMetadata (FR-013, DEC-044).
		if errors.Is(err, pdfcpu.ErrWrongPassword) {
			return Metadata{}, fmt.Errorf("%w: %v", ErrNoMetadata, err)
		}
		// Every other parse or validate failure is a real extraction error, so
		// the scanner surfaces it as a WARN instead of hiding it.
		return Metadata{}, fmt.Errorf("pdf: %w", err)
	}

	var m Metadata

	if pdfCtx.PageCount > 0 {
		pages := int32(pdfCtx.PageCount)
		m.PageCount = &pages
	}

	info := pdfCtx.XRefTable
	if info == nil {
		return m, nil
	}

	m.Title = strings.TrimSpace(info.Title)
	m.Publisher = strings.TrimSpace(info.Producer)

	// A PDF's Author field is one string holding any number of people, comma-
	// or ampersand-separated, with no convention. Splitting on both recovers
	// multiple authors without inventing structure that is not there.
	for _, name := range strings.FieldsFunc(info.Author, func(r rune) bool {
		return r == ',' || r == ';' || r == '&'
	}) {
		if name = strings.TrimSpace(name); name != "" {
			m.Authors = append(m.Authors, name)
		}
	}

	for kw := range strings.SplitSeq(info.Keywords, ",") {
		if kw = strings.TrimSpace(kw); kw != "" {
			m.Categories = append(m.Categories, kw)
		}
	}

	if info.Subject != "" {
		m.Description = strings.TrimSpace(info.Subject)
	}

	// FR-033: ISBN from XMP first, then the Info dictionary, only when the
	// checksum is valid. Invalid candidates are ignored, never stored.
	cands := pdfXMPISBNCandidates(info)
	for _, key := range []string{"ISBN", "isbn", "Isbn"} {
		if v, ok := info.Properties[key]; ok {
			cands = append(cands, v)
		}
	}
	for _, c := range cands {
		if assignValidISBN(&m, c) {
			break
		}
	}

	return m, nil
}

// maxXMPBytes bounds the XMP packet read and parsed; hostile packets larger
// than this are skipped.
const maxXMPBytes = 1 << 20

// assignValidISBN records raw as ISBN-10/13 only when it is checksum-valid.
func assignValidISBN(m *Metadata, raw string) bool {
	raw = strings.TrimSpace(raw)
	if len(raw) > 64 {
		return false
	}
	low := strings.ToLower(raw)
	for _, pre := range []string{"urn:isbn:", "isbn:", "isbn"} {
		if strings.HasPrefix(low, pre) {
			raw = strings.TrimSpace(raw[len(pre):])
			break
		}
	}
	if d, err := metadata.ValidISBN13(raw); err == nil {
		m.ISBN13 = d
		return true
	}
	if d, err := metadata.ValidISBN10(raw); err == nil {
		m.ISBN10 = d
		return true
	}
	return false
}

// pdfXMPISBNCandidates returns the text of dc:identifier and prism:isbn
// elements from the catalog's XMP metadata stream. Any failure yields nil.
func pdfXMPISBNCandidates(xt *model.XRefTable) (out []string) {
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()

	cat, err := xt.Catalog()
	if err != nil || cat == nil {
		return nil
	}
	obj, found := cat.Find("Metadata")
	if !found || obj == nil {
		return nil
	}
	sd, _, err := xt.DereferenceStreamDict(obj)
	if err != nil || sd == nil || int64(len(sd.Raw)) > maxXMPBytes {
		return nil
	}
	if err := sd.DecodeWithLimit(maxXMPBytes); err != nil {
		return nil
	}
	data := sd.Content
	if len(data) > maxXMPBytes {
		data = data[:maxXMPBytes]
	}

	dec := xml.NewDecoder(io.LimitReader(bytes.NewReader(data), maxXMPBytes))
	depth, capDepth := 0, 0 // capDepth>0 while inside a candidate element
	var text strings.Builder
	flush := func() {
		if v := strings.TrimSpace(text.String()); v != "" && len(out) < 16 {
			out = append(out, v)
		}
		text.Reset()
	}
	for range 100000 {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > 64 {
				return out
			}
			name := strings.ToLower(t.Name.Local)
			switch {
			case capDepth == 0 && (name == "identifier" || name == "isbn"):
				capDepth = depth
			case capDepth > 0 && name == "li":
				flush()
			}
			// ISBN as an attribute (rdf:Description prism:isbn="...").
			for _, a := range t.Attr {
				if strings.EqualFold(a.Name.Local, "isbn") {
					out = append(out, a.Value)
				}
			}
		case xml.CharData:
			if capDepth > 0 {
				text.Write(t)
			}
		case xml.EndElement:
			if capDepth > 0 && depth == capDepth {
				flush()
				capDepth = 0
			}
			depth--
		}
	}
	return out
}

// Cover implements Extractor.
//
// A PDF has no embedded cover image; the cover is the first page rendered,
// which needs a rasterizer. Deferred with the rest of page rendering.
func (p PDF) Cover(ctx context.Context, r io.ReaderAt, size int64) (Cover, error) {
	return Cover{}, ErrNoMetadata
}
