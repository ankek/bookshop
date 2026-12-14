# Format test fixtures

All fixtures are **self-authored** by `testdata/gen/main.go` (tiny, original
text such as "Test Book One" by "Fixture Author"; solid-colour 8x8 images).
No third-party or network-sourced content is included, so there is no external
licence to honour; the fixtures are released under the repository licence
(CC0-style, public domain intent).

Regenerate (needs a `7z`/`7za`/`7zr` CLI for CB7), from `bookshop-api/`:

    go run ./internal/format/testdata/gen

MOBI/AZW3 are structurally valid PalmDB + PalmDOC header + MOBI header
(length 232) + EXTH + full name, uncompressed text (compression = 1), one text
record. The PalmDOC encryption field (offset 0x0C of record 0) is 0 unless noted.
`go` ignores `testdata/` directories, so `go vet ./...` does not cover the
generator; vet it explicitly with `go vet ./internal/format/testdata/gen`.

## Expected metadata

| File | Title | Authors | Series | Lang | Notes |
|---|---|---|---|---|---|
| fb2/test-book-one.fb2 | Test Book One | Fixture Q. Author; Second Writer | Fixture Saga #1 | en | genre sf, year 2020, embedded PNG cover (`cover.png`) |
| fb2/test-book-two-cp1251.fb2 | Тестовая книга два | Иван Тестов | none | ru | encoding windows-1251, no cover |
| mobi/test-book-one.mobi | Test Book One | Fixture Author | none | en | EXTH 100,101 (Fixture Press),103,106 (2020-01-01),503,524 |
| mobi/test-book-two.mobi | Test Book Two | Fixture Author; Second Writer (two EXTH 100) | none | de | EXTH 524 = `de` |
| azw3/test-book-one.azw3 | Test Book One KF8 | Fixture Author | none | en | pure KF8: MOBI header version 8 |
| azw3/test-book-two-hybrid.azw3 | Test Book Two (MOBI6 part) / Test Book Two KF8 (KF8 part) | Fixture Author | none | fr | records: 0 MOBI6 rec0, 1 text, 2 `BOUNDARY`, 3 KF8 rec0, 4 text; EXTH 121 = 3 in first rec0 |
| cb7/test-comic-one.cb7 | Test Comic One | Writer: Fixture Author; Penciller: Fixture Artist | Fixture Comics #1 | en | 7z; 001.png, 002.png, 003.jpg, ComicInfo.xml, PageCount 3, year 2020 |
| cb7/test-comic-two.cb7 | Test Comic Two | Fixture Author; Second Writer | Fixture Comics #2 | ja | 7z; page01.jpg, page02.jpg, ComicInfo.xml, Manga=YesAndRightToLeft, year 2021 |

Books carry no series metadata in MOBI/AZW3 (EXTH has no standard series record).

## DRM fixtures (`drm/`)

| File | Expected DRM verdict | Detail |
|---|---|---|
| epub-content-encrypted.epub | DRM = true | `META-INF/encryption.xml` AES-128-CBC entry referencing `OEBPS/chapter1.xhtml` (content document) |
| epub-font-obfuscation-only.epub | DRM = false | `encryption.xml` only references `OEBPS/fonts/font.otf` with IDPF algorithm `http://www.idpf.org/2008/embedding` (font really obfuscated with SHA-1 of identifier `urn:uuid:fixture-font-only`). Title "Font Obfuscation Epub", author Fixture Author, en |
| mobi-encrypted-type2.mobi | DRM = true | PalmDOC encryption field = 2 (Mobipocket). Title "DRM Mobi Two" |
| mobi-encrypted-type1.mobi | DRM = true | encryption field = 1 (old). Title "DRM Mobi One" |

DRM EPUB titles: "DRM Content Epub" (author Fixture Author, en). Content is never decrypted; DRM is only flagged.

## Hostile fixtures (`hostile/`)

Every file must make an extractor fall back (error or empty result and
filename-based metadata) without panic or hang.

- truncated-header.mobi (60 bytes, inside PalmDB header), truncated-record0.mobi (140 bytes, inside record 0), truncated.azw3 (200), truncated.fb2 (400, unterminated XML), truncated.cb7 (40, partial 7z signature header), truncated.epub (300, partial zip)
- garbage.{mobi,azw3,fb2,cb7,epub}: 2048 bytes of seeded (`math/rand`, seed 42) random data with valid extension
- empty.mobi: zero bytes
