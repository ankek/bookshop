package scanner

import (
	"context"
	"os"
	"sort"

	"github.com/bookshop-app/bookshop/internal/format"
	"github.com/bookshop-app/bookshop/internal/fswalk"
	"github.com/bookshop-app/bookshop/internal/pathx"
)

// Walk enumerates the book files under a library's paths.
//
// Recognition is by extension, matching the Java app. Files whose extension is
// not a book format are skipped silently — a library folder legitimately holds
// cover art, sidecars, and clutter.
//
// With scanArchives on, .zip files are yielded as ArchiveCandidates under the
// same dedup, dot-file and dot-dir rules; they are never FoundFiles (their
// entries are, via expandArchives). With it off zips are ignored as before.
func Walk(ctx context.Context, resolver *pathx.Resolver, libraryPaths []string, scanArchives bool) ([]FoundFile, []ArchiveCandidate, error) {
	w, err := walkLibrary(ctx, resolver, libraryPaths, scanArchives, nil)
	return w.found, w.candidates, err
}

// walkResult is everything one full walk of a library produces.
type walkResult struct {
	found       []FoundFile
	candidates  []ArchiveCandidate
	stats       fswalk.Stats
	unreachable []string
}

// walkLibrary walks every library path with fswalk (symlink-following, FR-016)
// in path order, deduplicating across paths by logical sub-path. knownDirs
// reports directories whose children the index already holds, so a known
// directory link that stops resolving is reported unreachable (A35).
func walkLibrary(ctx context.Context, resolver *pathx.Resolver, libraryPaths []string, scanArchives bool, knownDirs func(string) bool) (walkResult, error) {
	var out walkResult
	seen := make(map[string]struct{})
	var items []fswalk.Item
	unreach := map[string]struct{}{}

	for _, libPath := range libraryPaths {
		res, err := fswalk.Walk(ctx, resolver, libPath, fswalk.Options{
			ScanArchives: scanArchives,
			KnownDirs:    knownDirs,
			OnEntry: func(e fswalk.Entry) error {
				name := e.Name
				fileType, ok := format.TypeForPath(name)
				isZip := false
				if !ok {
					if !scanArchives || !format.IsArchiveContainer(name) {
						return nil
					}
					isZip = true
				}
				// Two library paths may overlap, or one may be nested inside
				// another. Deduplicating by sub-path keeps a file from
				// becoming two books.
				if _, dup := seen[e.Logical]; dup {
					return nil
				}
				seen[e.Logical] = struct{}{}

				if isZip {
					out.candidates = append(out.candidates, ArchiveCandidate{
						SubPath: e.Logical,
						Name:    name,
						Size:    e.Info.Size(),
						ModUnix: e.Info.ModTime().Unix(),
					})
					return nil
				}
				out.found = append(out.found, FoundFile{
					SubPath:  e.Logical,
					FileName: name,
					FileType: fileType,
					Size:     e.Info.Size(),
					ModUnix:  e.Info.ModTime().Unix(),
				})
				return nil
			},
		})
		items = append(items, res.Stats.Items...)
		out.stats.Followed += res.Stats.Followed
		out.stats.Escaped += res.Stats.Escaped
		out.stats.Loops += res.Stats.Loops
		out.stats.Dangling += res.Stats.Dangling
		for _, u := range res.Unreachable {
			unreach[u] = struct{}{}
		}
		if err != nil {
			// A single unreachable folder is reported to the caller, which
			// decides whether the library as a whole is unreachable.
			return walkResult{}, err
		}
	}

	sort.SliceStable(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	if len(items) > fswalk.MaxItems {
		items = items[:fswalk.MaxItems]
	}
	out.stats.Items = items
	for u := range unreach {
		out.unreachable = append(out.unreachable, u)
	}
	sort.Strings(out.unreachable)
	return out, nil
}

// PathsReachable reports whether every library path currently exists and is
// readable.
//
// This is checked before a scan concludes anything about missing files: an
// unmounted NAS presents as an empty or absent directory, and the difference
// between "the library is empty" and "the disk is gone" is the difference
// between a correct rescan and destroying a user's library.
func PathsReachable(resolver *pathx.Resolver, libraryPaths []string) bool {
	for _, p := range libraryPaths {
		abs, err := resolver.ResolveExisting(pathx.RootLibrary, p)
		if err != nil {
			return false
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			return false
		}
		f, err := os.Open(abs)
		if err != nil {
			return false
		}
		f.Close()
	}
	return true
}
