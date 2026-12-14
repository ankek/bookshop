# Google Books fixtures

Replayed by `providertest.NewServer` / `NewTLSServer` in `googlebooks_test.go`. Tests never dial a live host
(`providertest.NoLiveDial` / `Server.Transport` fail the test on any non-loopback dial).

## Provenance

Authored 2026-10-28 from the documented Books API v1 response schema (research R-2): the `books#volumes` list and
`books#volume` resources, and Google's JSON error envelope (`error.code`, `error.errors[].reason`, `error.status`, and the
newer `error.details[]` `google.rpc.ErrorInfo` form). No live response was captured. Volume ids are fabricated in Google's
12-character `[A-Za-z0-9_-]` format; ISBNs are real, checksum-valid ISBNs; descriptions are short, self-written excerpts
(not publisher copy).

Source URL patterns the fixtures stand in for (`{base}` = `GOOGLEBOOKS_BASE_URL`, default `https://www.googleapis.com`):

| Fixture | Request |
|---|---|
| `volumes-isbn-hit.json` | `GET {base}/books/v1/volumes?q=isbn:9780547928227&maxResults=5&printType=books` |
| `volumes-search.json` | `GET {base}/books/v1/volumes?q=intitle:"Dune" inauthor:"Frank Herbert"&maxResults=5&printType=books` |
| `volumes-empty.json` | any `volumes?q=...` with no hit (no `items` key) |
| `volume-hbT1kQAAQBAJ.json` | `GET {base}/books/v1/volumes/hbT1kQAAQBAJ` (full projection, larger `imageLinks`) |
| `volume-cover-template.json` | a volume whose `imageLinks.thumbnail` points at the test cover server (`{{COVER_BASE}}` is replaced at test time) |
| `volume-no-cover.json`, `volume-no-id.json` | volumes missing `imageLinks` / `id` |
| `error-429.json` | 429 `RESOURCE_EXHAUSTED`, reason `rateLimitExceeded` |
| `error-403-daily.json` | over-quota 403, reason `dailyLimitExceeded` (keyless or exhausted project quota) |
| `error-403-ratelimit-details.json` | over-quota 403 in the `details[].reason = RATE_LIMIT_EXCEEDED` form |
| `error-403-forbidden.json` | non-quota 403 (`accessNotConfigured`): stays an HTTP error, not rate limited |
| `error-404.json`, `error-500.json` | volume not found; backend error |
| `malformed.json` | truncated JSON body |

Cases covered by `volumes-search.json`: several hits (7 items, capped to 5 candidates), missing fields, ISBN-10 only
(converted to ISBN-13), an invalid ISBN-13 (dropped), a non-Google cover host (dropped), an id outside the volume-id format
(skipped), an oversized and duplicated `categories` list (capped at 10), lenient `publishedDate` (`1990-09`, RFC 3339,
`202?`), duplicate/blank authors.

## Re-capture (manual, not part of CI)

```sh
curl -s 'https://www.googleapis.com/books/v1/volumes?q=isbn:9780547928227&maxResults=5&printType=books' | jq . > /tmp/gb.json
curl -s 'https://www.googleapis.com/books/v1/volumes/<id>' | jq . > /tmp/gb-volume.json
```

Never add `key=` to a captured URL that is committed or pasted anywhere. Trim captured content to the fields the adapter
reads, keep descriptions to a one-sentence excerpt, replace ids/ISBNs only with checksum-valid values, and record the
capture date here.
