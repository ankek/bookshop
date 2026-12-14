package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"

	"github.com/bookshop-app/bookshop/internal/domain"
	"github.com/bookshop-app/bookshop/internal/format"
)

// Kind is what a readable archive turned out to be.
type Kind string

// Archive kinds. The zero value "" is "not classified".
const (
	KindContainer Kind = "CONTAINER"
	KindComic     Kind = "COMIC"
	KindEmpty     Kind = "EMPTY"
)

// Classify decides Container / Comic / Empty (A11, R-13): any book entry
// makes a container; otherwise, with CBX allowed, at least two images and no
// stray file make a comic; anything else is empty.
func Classify(ix Index, cbxAllowed bool) Kind {
	images := 0
	for _, e := range ix.Entries {
		if _, ok := format.TypeForPath(e.Name); ok {
			return KindContainer
		}
		if format.IsImage(e.Name) {
			images++
		}
	}
	if cbxAllowed && ix.Other == 0 && images >= 2 {
		return KindComic
	}
	return KindEmpty
}

// IndexSignature identifies the indexer version plus the allowed formats (R-10):
// the first 16 hex chars of sha256("v<IndexerVersion>|<sorted formats joined by ,>").
func IndexSignature(allowed []domain.FileType) string {
	fs := make([]string, len(allowed))
	for i, t := range allowed {
		fs[i] = string(t)
	}
	sort.Strings(fs)
	sum := sha256.Sum256([]byte("v" + strconv.Itoa(IndexerVersion) + "|" + strings.Join(fs, ",")))
	return hex.EncodeToString(sum[:])[:16]
}
