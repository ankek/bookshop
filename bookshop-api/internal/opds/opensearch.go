package opds

import "encoding/xml"

const openSearchNS = "http://a9.com/-/spec/opensearch/1.1/"

type openSearchDescription struct {
	XMLName     xml.Name `xml:"OpenSearchDescription"`
	NS          string   `xml:"xmlns,attr"`
	ShortName   string   `xml:"ShortName"`
	Description string   `xml:"Description"`
	URL         openSearchURL
}

type openSearchURL struct {
	XMLName  xml.Name `xml:"Url"`
	Type     string   `xml:"type,attr"`
	Template string   `xml:"template,attr"`
}

// RenderOpenSearch marshals the OpenSearch description for the catalog rooted at base.
func RenderOpenSearch(base string) ([]byte, error) {
	d := openSearchDescription{
		NS:          openSearchNS,
		ShortName:   "BookShop",
		Description: "Search the BookShop catalog",
		URL: openSearchURL{
			Type:     acquisitionType,
			Template: clean(base) + "/search?q={searchTerms}&page={startPage?}",
		},
	}
	body, err := xml.MarshalIndent(d, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xmlDecl), body...), nil
}
