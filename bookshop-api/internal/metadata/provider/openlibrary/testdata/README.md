# Open Library fixtures

Replay fixtures for `openlibrary_test.go` (research R-2, FR-016). Tests serve them through
`providertest.NewServer`/`NewTLSServer`; every test client dials loopback only, so CI never reaches
`openlibrary.org` or `covers.openlibrary.org`.

## Source URL patterns

| Fixture | Endpoint pattern | Origin |
|---|---|---|
| `edition_OL7353617M.json` | `GET https://openlibrary.org/books/{OL…M}.json` (also the target of `GET /isbn/9780140328721.json`, which answers `302 Location: /books/OL7353617M.json`) | captured 2026-10-28, trimmed (`source_records`, `local_id`, `classifications` dropped) |
| `work_OL45804W.json` | `GET https://openlibrary.org/works/{OL…W}.json` | captured 2026-10-28; description cut to a short excerpt, `covers` and `subjects` shortened (16 subjects kept so the cap of 10 and case-insensitive de-duplication are exercised) |
| `author_OL34184A.json` | `GET https://openlibrary.org/authors/{OL…A}.json` | captured 2026-10-28, trimmed to name fields |
| `edition_OL26211572M.json` | `GET https://openlibrary.org/isbn/9780552124751.json` → `/books/OL26211572M.json` | captured 2026-10-28, trimmed (edition without `authors`, with `series: ["Discworld #1"]`) |
| `work_OL453657W.json` | `GET https://openlibrary.org/works/OL453657W.json` | captured 2026-10-28; description cut to one sentence, subjects shortened |
| `author_OL25712A.json` | `GET https://openlibrary.org/authors/OL25712A.json` | authored from the captured shape |
| `search_fantastic_mr_fox.json` | `GET https://openlibrary.org/search.json?title=…&author=…&limit=5&fields=…` | captured 2026-10-28 (5 docs), lists trimmed; one doc with a malformed `key` and two extra docs added so the skip and the 5-candidate cap are exercised |
| `search_empty.json` | `GET /search.json?title=zzqqxxnotabook…` | captured 2026-10-28 (no hit) |
| `edition_html_OL1000001M.json`, `author_OL100000{1,2}A.json` | edition / author shape | authored: HTML + `<script>` in the description, `c1975` date, MARC `ger`, ISBN-10 only (one invalid), page count as a string, non-string subjects, five author keys (cap 3) |
| `edition_minimal_OL3M.json` | edition shape | authored: title only, `zxx` language, `n.d.` date, empty `covers` (missing fields stay absent) |
| `redirect_OL2M.json`, `redirect_loop_OL4M.json` | `{"type":{"key":"/type/redirect"},"location":…}` records Open Library serves for merged keys | authored |
| `deleted_OL5M.json` | `{"type":{"key":"/type/delete"}}` | authored |
| `malformed.json` | truncated JSON | authored |

Status-only answers (404, 410, 429, 500, 502, 503) and HTTP redirects are declared inline as
`providertest.Route`s in the test, not as files. Cover bodies are inline fake bytes.

Observed on 2026-10-28 and encoded in the adapter:

- `/isbn/{isbn}.json` answers `302` to `/books/{OL…M}.json` on the same host.
- `https://covers.openlibrary.org/b/id/{id}-L.jpg` answers `302` to `https://archive.org/download/…`,
  which answers `302` to `https://ia*.us.archive.org/view_archive.php?…`. The cover allowlist therefore
  includes `archive.org` and `*.us.archive.org` (https, default port) **only** when the configured
  covers base host is `covers.openlibrary.org`.
- Search documents are work-level (`key: /works/OL…W`) and aggregate every edition's ISBNs,
  publishers and languages.

## Re-capture (manual, never in CI)

Open Library asks clients to identify themselves; send the A40 User-Agent and stay well under
1 request/second:

```sh
UA='BookShop/dev (+https://github.com/bookshop-app/bookshop; self-hosted)'
curl -sS -A "$UA" -o edition.json https://openlibrary.org/books/OL7353617M.json
curl -sS -A "$UA" -o work.json    https://openlibrary.org/works/OL45804W.json
curl -sS -A "$UA" -o author.json  https://openlibrary.org/authors/OL34184A.json
curl -sS -A "$UA" -o search.json \
  'https://openlibrary.org/search.json?title=fantastic+mr+fox&author=dahl&limit=5&fields=key,title,subtitle,author_name,first_publish_year,language,subject,number_of_pages_median,cover_i'
curl -sS -A "$UA" -o /dev/null -w '%{http_code} %{redirect_url}\n' https://covers.openlibrary.org/b/id/8739161-L.jpg
```

Then trim: drop bookkeeping fields, keep descriptions to a short excerpt (no long copyrighted
text), keep the hand-made edge cases above, and re-run
`go test -race -cover ./internal/metadata/provider/openlibrary/`. Expected values live in the
test tables; update them in the same change.
