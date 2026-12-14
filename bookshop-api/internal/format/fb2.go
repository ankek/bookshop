package format

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// FB2 extracts metadata and the embedded cover from FictionBook 2 files.
//
// The file is always read with a streaming xml.Decoder, never into a DOM: an
// FB2 can carry many megabytes of base64 images and the scanner may process
// tens of thousands of files. Extract stops at </description>; Cover streams
// to the matching <binary> and keeps only that one.
type FB2 struct{}

// FileType implements Extractor.
func (FB2) FileType() domain.FileType { return domain.FileTypeFB2 }

// maxFB2CoverBase64 caps the base64 text accepted for the cover binary. It is
// derived from maxCoverBytes so FB2 and the other extractors agree on the
// largest decoded cover.
const maxFB2CoverBase64 = maxCoverBytes/3*4 + 16

// maxFB2Description caps the annotation text kept in Metadata.
const maxFB2Description = 64 << 10

// Extract implements Extractor.
func (FB2) Extract(ctx context.Context, r io.ReaderAt, size int64) (Metadata, error) {
	res, err := scanFB2(ctx, r, size, false)
	if err != nil {
		return Metadata{}, err
	}
	return res.meta, nil
}

// Cover implements Extractor. The cover is the <binary> referenced by
// <coverpage><image l:href="#id"/>.
func (FB2) Cover(ctx context.Context, r io.ReaderAt, size int64) (Cover, error) {
	res, err := scanFB2(ctx, r, size, true)
	if err != nil {
		return Cover{}, err
	}
	if res.cover == nil {
		return Cover{}, ErrNoMetadata
	}
	return *res.cover, nil
}

type fb2Result struct {
	meta  Metadata
	cover *Cover
}

type fb2Author struct{ first, middle, last, nick string }

func (a fb2Author) String() string {
	var parts []string
	for _, p := range []string{a.first, a.middle, a.last} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) > 0 {
		return strings.Join(parts, " ")
	}
	return strings.TrimSpace(a.nick)
}

// scanFB2 makes one streaming pass. With wantCover it continues past the
// description to find the cover binary; otherwise it stops at </description>.
func scanFB2(ctx context.Context, r io.ReaderAt, size int64, wantCover bool) (fb2Result, error) {
	var res fb2Result
	if err := ctx.Err(); err != nil {
		return res, err
	}

	dec := xml.NewDecoder(io.NewSectionReader(r, 0, size))
	dec.CharsetReader = fb2CharsetReader

	var (
		path        []string
		sawRoot     bool
		doneDesc    bool
		titleInfos  int
		curAuthor   *fb2Author
		text        strings.Builder
		desc        strings.Builder
		titleYear   string
		publishYear string
		coverID     string
		inAnnot     bool
		binaryType  string
		binaryB64   []byte
		inCover     bool
		tokens      int
	)

	at := func(parts ...string) bool {
		if len(path) < len(parts) {
			return false
		}
		return strings.Join(path[len(path)-len(parts):], "/") == strings.Join(parts, "/")
	}
	// Only the first <title-info> counts; <src-title-info> describes the
	// original of a translation and is ignored.
	underTitleInfo := func() bool {
		return titleInfos == 1 && len(path) >= 3 && path[1] == "description" && path[2] == "title-info"
	}

	for {
		tokens++
		if tokens%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return res, err
			}
		}
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				if !sawRoot {
					return res, errors.New("fb2: no FictionBook root element")
				}
				if !doneDesc {
					return res, errors.New("fb2: unexpected end of file inside description")
				}
				if wantCover && inCover {
					return res, errors.New("fb2: unexpected end of file inside cover binary")
				}
				return res, nil
			}
			return res, fmt.Errorf("fb2: %w", err)
		}

		switch t := tok.(type) {
		case xml.StartElement:
			name := t.Name.Local
			if len(path) == 0 {
				if name != "FictionBook" {
					return res, fmt.Errorf("fb2: unexpected root element %q", name)
				}
				sawRoot = true
			}
			path = append(path, name)
			if !inAnnot {
				text.Reset()
			}

			switch {
			case name == "title-info" && len(path) == 3 && path[1] == "description":
				titleInfos++
			case name == "author" && underTitleInfo() && len(path) == 4:
				curAuthor = &fb2Author{}
			case name == "annotation" && underTitleInfo() && len(path) == 4:
				inAnnot = true
			case name == "sequence" && underTitleInfo() && len(path) == 4:
				if res.meta.SeriesName == "" {
					res.meta.SeriesName = strings.TrimSpace(fb2Attr(t, "name"))
					if n, err := strconv.ParseFloat(strings.TrimSpace(fb2Attr(t, "number")), 64); err == nil {
						res.meta.SeriesNumber = &n
					}
				}
			case name == "image" && at("title-info", "coverpage", "image") && titleInfos == 1:
				if coverID == "" {
					coverID = strings.TrimPrefix(strings.TrimSpace(fb2Href(t)), "#")
				}
			case name == "binary" && len(path) == 2 && doneDesc && wantCover && coverID != "":
				if strings.TrimSpace(fb2Attr(t, "id")) == coverID && res.cover == nil {
					binaryType = strings.TrimSpace(fb2Attr(t, "content-type"))
					binaryB64 = binaryB64[:0]
					inCover = true
				}
			}

		case xml.CharData:
			switch {
			case inCover:
				if len(binaryB64)+len(t) > maxFB2CoverBase64 {
					return res, errors.New("fb2: cover binary exceeds size limit")
				}
				binaryB64 = append(binaryB64, t...)
			case inAnnot:
				if desc.Len() < maxFB2Description {
					text.Write(t)
				}
			case len(path) >= 3 && path[1] == "description":
				if text.Len() < 4096 {
					text.Write(t)
				}
			}

		case xml.EndElement:
			name := t.Name.Local
			val := strings.TrimSpace(text.String())

			switch {
			case inCover && name == "binary":
				raw, err := decodeFB2Base64(binaryB64)
				if err != nil {
					return res, fmt.Errorf("fb2: decode cover: %w", err)
				}
				if len(raw) == 0 || len(raw) > maxCoverBytes {
					return res, errors.New("fb2: cover binary empty or too large")
				}
				ct := binaryType
				if !strings.HasPrefix(ct, "image/") {
					ct = sniffImageType(raw)
				}
				res.cover = &Cover{Data: raw, ContentType: ct}
				return res, nil
			case inAnnot && name == "p":
				if s := val; s != "" && desc.Len() < maxFB2Description {
					if desc.Len() > 0 {
						desc.WriteString("\n\n")
					}
					desc.WriteString(collapseSpace(s))
				}
			case inAnnot && name == "annotation":
				// Annotations without <p> children carry bare text.
				if desc.Len() == 0 && val != "" {
					desc.WriteString(collapseSpace(val))
				}
				inAnnot = false
				res.meta.Description = strings.TrimSpace(desc.String())
			case curAuthor != nil && name == "author":
				if s := curAuthor.String(); s != "" {
					res.meta.Authors = append(res.meta.Authors, s)
				}
				curAuthor = nil
			case curAuthor != nil && len(path) == 5:
				switch name {
				case "first-name":
					curAuthor.first = val
				case "middle-name":
					curAuthor.middle = val
				case "last-name":
					curAuthor.last = val
				case "nickname":
					curAuthor.nick = val
				}
			case name == "book-title" && underTitleInfo() && len(path) == 4:
				if res.meta.Title == "" {
					res.meta.Title = collapseSpace(val)
				}
			case name == "lang" && underTitleInfo() && len(path) == 4:
				if res.meta.Language == "" {
					res.meta.Language = normalizeLanguage(val)
				}
			case name == "genre" && underTitleInfo() && len(path) == 4:
				if val != "" {
					res.meta.Categories = append(res.meta.Categories, val)
				}
			case name == "date" && underTitleInfo() && len(path) == 4:
				titleYear = val
			case name == "publisher" && at("description", "publish-info", "publisher"):
				res.meta.Publisher = collapseSpace(val)
			case name == "isbn" && at("description", "publish-info", "isbn"):
				assignISBN(&res.meta, val)
			case name == "year" && at("description", "publish-info", "year"):
				publishYear = val
			case name == "description" && len(path) == 2:
				doneDesc = true
				for _, y := range []string{publishYear, titleYear} {
					if y == "" {
						continue
					}
					if ts, ok := parseFlexibleDate(y); ok {
						res.meta.PublishedAt = &ts
						break
					}
				}
				if !wantCover {
					return res, nil
				}
				if coverID == "" {
					return res, nil
				}
			}

			if !inAnnot || name == "p" {
				text.Reset()
			}
			path = path[:len(path)-1]
		}
	}
}

// fb2Attr returns the value of an attribute by local name.
func fb2Attr(se xml.StartElement, local string) string {
	for _, a := range se.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// fb2Href returns the xlink href of an <image>, whatever prefix it was bound to.
func fb2Href(se xml.StartElement) string { return fb2Attr(se, "href") }

func collapseSpace(s string) string { return strings.Join(strings.Fields(s), " ") }

// decodeFB2Base64 tolerates the line breaks and indentation real files add.
func decodeFB2Base64(b []byte) ([]byte, error) {
	clean := bytes.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		}
		return r
	}, b)
	out := make([]byte, base64.StdEncoding.DecodedLen(len(clean)))
	n, err := base64.StdEncoding.Decode(out, clean)
	if err != nil {
		// Some producers omit padding. The raw decoder needs its own buffer:
		// StdEncoding.DecodedLen undercounts for unpadded input.
		raw := bytes.TrimRight(clean, "=")
		out = make([]byte, base64.RawStdEncoding.DecodedLen(len(raw)))
		n2, err2 := base64.RawStdEncoding.Decode(out, raw)
		if err2 != nil {
			return nil, err
		}
		n = n2
	}
	return out[:n], nil
}

// sniffImageType identifies the common cover formats by magic bytes.
func sniffImageType(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte("\x89PNG")):
		return "image/png"
	case bytes.HasPrefix(b, []byte("\xff\xd8")):
		return "image/jpeg"
	case bytes.HasPrefix(b, []byte("GIF8")):
		return "image/gif"
	case len(b) > 12 && string(b[8:12]) == "WEBP":
		return "image/webp"
	}
	return "application/octet-stream"
}

// fb2CharsetReader supports the encodings FB2 files use in practice. Anything
// else is an error, which makes the scanner fall back to filename metadata.
func fb2CharsetReader(charset string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(charset)) {
	case "utf-8", "utf8", "us-ascii", "ascii":
		return input, nil
	case "windows-1251", "cp1251", "cp-1251":
		return &cp1251Reader{r: input}, nil
	case "windows-1252", "cp1252", "cp-1252",
		"iso-8859-1", "iso8859-1", "iso_8859-1", "latin1", "latin-1", "l1":
		// All Latin-1 labels decode as windows-1252, as browsers/WHATWG do:
		// real files that say ISO-8859-1 almost always carry 1252 bytes, and
		// the two only differ in 0x80-0x9F (C1 controls vs. € and curly quotes).
		return charmap.Windows1252.NewDecoder().Reader(input), nil
	default:
		return nil, fmt.Errorf("fb2: unsupported encoding %q", charset)
	}
}

// cp1251High maps bytes 0x80..0xBF of windows-1251 to Unicode; 0xC0..0xFF are
// the contiguous Cyrillic block U+0410..U+044F. 0x98 is unassigned and maps to
// U+FFFD.
var cp1251High = [64]rune{
	0x0402, 0x0403, 0x201A, 0x0453, 0x201E, 0x2026, 0x2020, 0x2021,
	0x20AC, 0x2030, 0x0409, 0x2039, 0x040A, 0x040C, 0x040B, 0x040F,
	0x0452, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014,
	utf8.RuneError, 0x2122, 0x0459, 0x203A, 0x045A, 0x045C, 0x045B, 0x045F,
	0x00A0, 0x040E, 0x045E, 0x0408, 0x00A4, 0x0490, 0x00A6, 0x00A7,
	0x0401, 0x00A9, 0x0404, 0x00AB, 0x00AC, 0x00AD, 0x00AE, 0x0407,
	0x00B0, 0x00B1, 0x0406, 0x0456, 0x0491, 0x00B5, 0x00B6, 0x00B7,
	0x0451, 0x2116, 0x0454, 0x00BB, 0x0458, 0x0405, 0x0455, 0x0457,
}

// cp1251Reader converts windows-1251 bytes to UTF-8 as a stream.
type cp1251Reader struct {
	r   io.Reader
	buf []byte
	pen []byte
}

func (c *cp1251Reader) Read(p []byte) (int, error) {
	if len(p) < utf8.UTFMax {
		return 0, io.ErrShortBuffer
	}
	if len(c.pen) == 0 {
		if c.buf == nil {
			c.buf = make([]byte, 4096)
		}
		n, err := c.r.Read(c.buf[:min(len(c.buf), len(p)/utf8.UTFMax)])
		out := make([]byte, 0, n*2)
		for _, b := range c.buf[:n] {
			switch {
			case b < 0x80:
				out = append(out, b)
			case b < 0xC0:
				out = utf8.AppendRune(out, cp1251High[b-0x80])
			default:
				out = utf8.AppendRune(out, 0x0410+rune(b-0xC0))
			}
		}
		c.pen = out
		if len(c.pen) == 0 {
			return 0, err
		}
		// A non-nil err is surfaced once the pending bytes drain.
		k := copy(p, c.pen)
		c.pen = c.pen[k:]
		if len(c.pen) == 0 {
			return k, err
		}
		return k, nil
	}
	k := copy(p, c.pen)
	c.pen = c.pen[k:]
	return k, nil
}
