package opds

import (
	"encoding/xml"
	"time"
)

const (
	xmlDecl = `<?xml version="1.0" encoding="UTF-8"?>`

	navigationType  = "application/atom+xml;profile=opds-catalog;kind=navigation"
	acquisitionType = "application/atom+xml;profile=opds-catalog;kind=acquisition"

	feedAuthor = "BookShop"
)

type xmlFeed struct {
	XMLName      xml.Name   `xml:"feed"`
	NS           string     `xml:"xmlns,attr"`
	NSDC         string     `xml:"xmlns:dc,attr"`
	NSOPDS       string     `xml:"xmlns:opds,attr"`
	NSOpenSearch string     `xml:"xmlns:opensearch,attr"`
	ID           string     `xml:"id"`
	Title        string     `xml:"title"`
	Updated      string     `xml:"updated"`
	Author       xmlPerson  `xml:"author"`
	Links        []xmlLink  `xml:"link"`
	TotalResults *int       `xml:"opensearch:totalResults"`
	ItemsPerPage *int       `xml:"opensearch:itemsPerPage"`
	StartIndex   *int       `xml:"opensearch:startIndex"`
	Entries      []xmlEntry `xml:"entry"`
}

type xmlPerson struct {
	Name string `xml:"name"`
}

type xmlLink struct {
	Rel    string `xml:"rel,attr"`
	Href   string `xml:"href,attr"`
	Type   string `xml:"type,attr,omitempty"`
	Title  string `xml:"title,attr,omitempty"`
	Length int64  `xml:"length,attr,omitempty"`
}

type xmlText struct {
	Type  string `xml:"type,attr"`
	Value string `xml:",chardata"`
}

type xmlCategory struct {
	Term string `xml:"term,attr"`
}

type xmlEntry struct {
	ID         string        `xml:"id"`
	Title      string        `xml:"title"`
	Updated    string        `xml:"updated"`
	Authors    []xmlPerson   `xml:"author"`
	Language   string        `xml:"dc:language,omitempty"`
	Publisher  string        `xml:"dc:publisher,omitempty"`
	Issued     string        `xml:"dc:issued,omitempty"`
	Identifier string        `xml:"dc:identifier,omitempty"`
	Categories []xmlCategory `xml:"category"`
	Summary    *xmlText      `xml:"summary"`
	Content    *xmlText      `xml:"content"`
	Links      []xmlLink     `xml:"link"`
}

// ContentType returns the HTTP content type of a feed kind.
func ContentType(k Kind) string {
	if k == Acquisition {
		return acquisitionType
	}
	return navigationType
}

// RenderAtom marshals a feed as an OPDS 1.2 Atom document.
func RenderAtom(f Feed) ([]byte, error) {
	doc := xmlFeed{
		NS:           "http://www.w3.org/2005/Atom",
		NSDC:         "http://purl.org/dc/terms/",
		NSOPDS:       "http://opds-spec.org/2010/catalog",
		NSOpenSearch: openSearchNS,
		ID:           clean(f.ID),
		Title:        clean(f.Title),
		Updated:      formatTime(f.Updated),
		Author:       xmlPerson{Name: feedAuthor},
		Links:        convertLinks(f.Links),
	}
	if p := f.Paging; p != nil {
		doc.TotalResults, doc.ItemsPerPage, doc.StartIndex = &p.TotalResults, &p.ItemsPerPage, &p.StartIndex
	}
	for _, e := range f.Entries {
		doc.Entries = append(doc.Entries, convertEntry(e))
	}
	body, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xmlDecl), body...), nil
}

func convertEntry(e Entry) xmlEntry {
	out := xmlEntry{
		ID:         clean(e.ID),
		Title:      clean(e.Title),
		Updated:    formatTime(e.Updated),
		Language:   clean(e.Language),
		Publisher:  clean(e.Publisher),
		Identifier: clean(e.Identifier),
		Links:      convertLinks(e.Links),
	}
	if e.Issued != nil {
		out.Issued = e.Issued.UTC().Format("2006-01-02")
	}
	for _, a := range e.Authors {
		out.Authors = append(out.Authors, xmlPerson{Name: clean(a)})
	}
	for _, c := range e.Categories {
		out.Categories = append(out.Categories, xmlCategory{Term: clean(c)})
	}
	out.Summary = textElement(e.Summary)
	out.Content = textElement(e.Content)
	return out
}

func convertLinks(in []Link) []xmlLink {
	var out []xmlLink
	for _, l := range in {
		out = append(out, xmlLink{
			Rel: clean(l.Rel), Href: clean(l.Href), Type: clean(l.Type), Title: clean(l.Title), Length: l.Length,
		})
	}
	return out
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func textElement(s string) *xmlText {
	s = clean(s)
	if s == "" {
		return nil
	}
	return &xmlText{Type: "text", Value: s}
}
