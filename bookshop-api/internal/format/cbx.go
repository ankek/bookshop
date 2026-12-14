package format

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/bookshop-app/bookshop/internal/domain"
)

// CBZ extracts metadata from comic archives (registered type CBX).
//
// Despite the name it handles both CBZ (zip) and CB7 (7z) archives: the
// container is detected from magic bytes (see openComicArchive). CBR stays
// extension-only (assumption A8).
type CBZ struct{}

// FileType implements Extractor.
func (CBZ) FileType() domain.FileType { return domain.FileTypeCBX }

// comicInfo is the ComicInfo.xml sidecar that comic tooling writes into the
// archive. It is the only structured metadata a comic archive carries.
type comicInfo struct {
	Title       string   `xml:"Title"`
	Series      string   `xml:"Series"`
	Number      string   `xml:"Number"`
	Count       int32    `xml:"Count"`
	Volume      int32    `xml:"Volume"`
	Summary     string   `xml:"Summary"`
	Year        int      `xml:"Year"`
	Month       int      `xml:"Month"`
	Day         int      `xml:"Day"`
	Writer      []string `xml:"Writer"`
	Penciller   []string `xml:"Penciller"`
	Publisher   string   `xml:"Publisher"`
	Genre       string   `xml:"Genre"`
	PageCount   int32    `xml:"PageCount"`
	LanguageISO string   `xml:"LanguageISO"`
}

// Extract implements Extractor.
func (c CBZ) Extract(ctx context.Context, r io.ReaderAt, size int64) (Metadata, error) {
	if err := ctx.Err(); err != nil {
		return Metadata{}, err
	}

	zr, err := openComicArchive(r, size)
	if err != nil {
		return Metadata{}, fmt.Errorf("open comic archive: %w", err)
	}

	var m Metadata

	// Page count is the image count, which is always available even when the
	// archive carries no ComicInfo.xml at all — the common case.
	pages := int32(len(imageEntries(zr)))
	if pages > 0 {
		m.PageCount = &pages
	}

	info := readComicInfo(zr)
	if info == nil {
		return m, nil
	}

	m.Title = strings.TrimSpace(info.Title)
	m.SeriesName = strings.TrimSpace(info.Series)
	m.Description = strings.TrimSpace(info.Summary)
	m.Publisher = strings.TrimSpace(info.Publisher)
	m.Language = normalizeLanguage(info.LanguageISO)

	if n, err := strconv.ParseFloat(strings.TrimSpace(info.Number), 64); err == nil {
		m.SeriesNumber = &n
	}

	// A comic's "authors" are its creators; writer first, then penciller,
	// which is the order a reader expects on a detail page.
	// Repeated <Writer>/<Penciller> elements (non-standard but seen in the
	// wild) are all kept; each element may itself be comma separated.
	for _, whos := range [][]string{info.Writer, info.Penciller} {
		for _, who := range whos {
			for name := range strings.SplitSeq(who, ",") {
				if name = strings.TrimSpace(name); name != "" {
					m.Authors = append(m.Authors, name)
				}
			}
		}
	}

	for g := range strings.SplitSeq(info.Genre, ",") {
		if g = strings.TrimSpace(g); g != "" {
			m.Categories = append(m.Categories, g)
		}
	}

	// ComicInfo's own PageCount wins when present: it counts story pages,
	// excluding covers and ads that are still images in the archive.
	if info.PageCount > 0 {
		count := info.PageCount
		m.PageCount = &count
	}

	if info.Year > 0 {
		month, day := info.Month, info.Day
		if month < 1 || month > 12 {
			month = 1
		}
		if day < 1 || day > 31 {
			day = 1
		}
		if t, ok := parseFlexibleDate(fmt.Sprintf("%04d-%02d-%02d", info.Year, month, day)); ok {
			m.PublishedAt = &t
		}
	}

	return m, nil
}

// Cover implements Extractor. The cover is the first image in page order.
func (c CBZ) Cover(ctx context.Context, r io.ReaderAt, size int64) (Cover, error) {
	if err := ctx.Err(); err != nil {
		return Cover{}, err
	}

	zr, err := openComicArchive(r, size)
	if err != nil {
		return Cover{}, fmt.Errorf("open comic archive: %w", err)
	}

	images := imageEntries(zr)
	if len(images) == 0 {
		return Cover{}, ErrNoMetadata
	}

	// Exactly one entry is opened for the cover. For a solid 7z archive that
	// still means decompressing everything before it in the solid block.
	data, err := readEntryCapped(zr, images[0], maxCoverBytes)
	if err != nil {
		return Cover{}, err
	}
	return Cover{Data: data, ContentType: contentTypeForImage(images[0].Name)}, nil
}

// imageEntries returns the archive's images in page order.
//
// Ordering is by name, which is how comic archives encode page order. Entries
// are sorted case-insensitively because archives mix "Page01.jpg" and
// "page02.jpg", and a case-sensitive sort would put every capital first and
// scramble the book.
func imageEntries(zr comicArchive) []archiveEntry {
	var out []archiveEntry
	for _, f := range zr.Entries() {
		if f.IsDir {
			continue
		}
		base := path.Base(f.Name)
		// Skip macOS resource forks, which are images by extension and would
		// otherwise become the cover.
		if strings.HasPrefix(base, ".") || strings.Contains(f.Name, "__MACOSX/") {
			continue
		}
		if isImageName(f.Name) {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}

func readComicInfo(zr comicArchive) *comicInfo {
	for _, f := range zr.Entries() {
		if f.IsDir || !strings.EqualFold(path.Base(f.Name), "ComicInfo.xml") {
			continue
		}
		rc, err := zr.Open(f)
		if err != nil {
			return nil
		}
		defer rc.Close()

		var info comicInfo
		dec := xml.NewDecoder(io.LimitReader(rc, maxXMLBytes))
		dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
		if err := dec.Decode(&info); err != nil {
			return nil
		}
		return &info
	}
	return nil
}

var imageExtensions = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".png": "image/png", ".gif": "image/gif",
	".webp": "image/webp", ".bmp": "image/bmp",
	".tif": "image/tiff", ".tiff": "image/tiff",
}

func isImageName(name string) bool {
	_, ok := imageExtensions[strings.ToLower(path.Ext(name))]
	return ok
}

func contentTypeForImage(name string) string {
	if ct, ok := imageExtensions[strings.ToLower(path.Ext(name))]; ok {
		return ct
	}
	return "application/octet-stream"
}
