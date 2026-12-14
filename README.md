BookShop is a self-hosted app that brings your entire book collection under one roof.<br/>
Organize, read, annotate, sync across devices, and share, all without relying on third-party services.
</p>

---

## ✨ Features

| | Feature | Description |
|:---:|:---|:---|
| 📚 | **Smart Shelves** | Custom and dynamic shelves that organize themselves with rule-based Magic Shelves, filters, and full-text search |
| 🔍 | **Automatic Metadata** | Covers, descriptions, series, ISBNs and more fetched from Open Library and Google Books on request, with per-field locks, provenance, bulk edit and a review queue. Nothing is looked up unless you ask (see [privacy](#-metadata-enrichment--privacy)) |
| 📖 | **Built-in Reader** | Open PDFs, EPUBs, and comics right in the browser with annotations, highlights, and reading progress |
| 🔄 | **Device Sync** | Browse and download your library from any OPDS-compatible e-reader app (KOReader, Foliate and others). Kobo sync and KOReader progress sync are planned |
| 👥 | **Multi-User Ready** | Individual shelves, progress, and preferences per user with local or OIDC authentication |
| 📥 | **import** | Drop files into a watched folder and BookShop detects, enriches, and queues them for import automatically |
| 📧 | **One-Click Sharing** | Send any book to a Kindle, an email address, or a friend instantly |

---

## 🚀 Quick Start

All you need is [Docker](https://docs.docker.com/get-docker/) and [Docker Compose](https://docs.docker.com/compose/install/).

### Step 1: Get the Compose File

Copy [`example-docker/docker-compose.yml`](example-docker/docker-compose.yml) to a new folder on your server (or clone this repository and work inside `example-docker/`). It runs two containers: BookShop and PostgreSQL.

### Step 2: Environment Configuration

Create a `.env` file **next to** `docker-compose.yml`:

```ini
# Required: the PostgreSQL password. Compose refuses to start without it.
DB_PASSWORD=change-me

# Application (optional, defaults shown)
APP_USER_ID=1000
APP_GROUP_ID=1000
TZ=Etc/UTC
```

### Step 3: Launch

```bash
docker compose up -d
```

The compose file creates `./library`, `./import`, `./data` and `./postgres` beside itself. Put your books under `./library`.

Open **http://localhost:8080**, create your admin account, and start building your library.

If port 8080 is already in use, `docker compose up` fails with "port is already allocated". Change the host side of the `ports:` mapping in `docker-compose.yml` (format `host:container`), for example `"9090:8080"`, and open http://localhost:9090 instead. Leave the container side at `8080`.

### Removing BookShop

The PostgreSQL container runs as uid 70 and owns `./postgres` (mode 700), so a normal user cannot delete it. Stop the stack first, then remove the folder with sudo or from a throwaway container:

```bash
docker compose down -v
sudo rm -rf ./postgres
# or, without sudo:
docker run --rm -v "$PWD":/w alpine rm -rf /w/postgres
```

This deletes the database. Your books in `./library` are untouched.

### Health check and image tags

`GET /api/v1/healthcheck` is public and returns `{"status":"UP"}`. The image's built-in Docker `HEALTHCHECK` calls it, so `docker ps` shows whether the app is healthy.

Images are published to `ghcr.io/ankek/bookshop` for `linux/amd64` and `linux/arm64`:

| Tag | Published when |
|:---|:---|
| `latest` | A release tag `vX.Y.Z` is pushed |
| `X.Y.Z`, `X.Y` | A release tag `vX.Y.Z` is pushed |
| `edge` | Every push to `main` (may be unreleased) |

The example compose file uses `latest`. Pin `X.Y.Z` if you want upgrades to be deliberate.

### Optional settings

Set these in the `environment:` block of the `bookshop` service. Both `READ_ONLY_STORAGE` and `ALLOWED_ORIGINS` appear, commented out, in the example compose file.

| Variable | Effect |
|:---|:---|
| `READ_ONLY_STORAGE=true` | For storage where writes are unsafe (NAS, network mounts). All write and reorganize actions become unavailable. Watching still works. |
| `ALLOWED_ORIGINS` | Comma-separated origins allowed cross-origin. Leave unset for same-origin. `*` is refused and the app will not start. |
| `TRUSTED_PROXIES` | Comma-separated CIDR list of reverse proxies you trust (default: empty). Login and token-refresh rate limiting uses `X-Forwarded-For` as the client address only when the request comes from an address in this list; otherwise the header is ignored. Leave it empty if BookShop is not behind a reverse proxy. |

> **Status:** this repository is a ground-up rewrite in Go and PostgreSQL, built from the specification in
> `input.md` and the analysis in `reverse-engineering.md`. What runs today is the thin MVP — libraries,
> scanning, metadata and covers for EPUB, PDF and CBZ, metadata editing and enrichment, browsing, search, download, users and capabilities,
> and the web client for all of it. The features table above describes the destination; `api-structure.md`
> §13 says exactly how far along the way it is.


---

## 📥 import: Zero-Effort Import

Drop book files into a folder. BookShop picks them up, pulls metadata, and queues everything for your review.

```mermaid
graph LR
    A[📁 Drop Files] --> B[🔍 Auto-Detect]
    B --> C[📊 Extract Metadata]
    C --> D[✅ Review & Import]
```

| Step | What Happens |
|:---|:---|
| 1. **Watch** | BookShop monitors the import folder around the clock |
| 2. **Detect** | New files are picked up and parsed automatically |
| 3. **Enrich** | Metadata is fetched from Google Books and Open Library |
| 4. **Import** | You review, tweak if needed, and add to your library |

Mount the volume in `docker-compose.yml`:

```yaml
volumes:
  - ./import:/import
```

---

## 👀 Watching Libraries

A library can watch its folder and keep the index in step as you add, rename, and remove files. Turn on **Watch for changes** in the library form. Libraries start with watching off.

A changed book file (size or modified time) refreshes its title, authors, categories, DRM flag and cover on the next rescan or watcher event, and rows scanned before DRM detection refresh when their file is touched.

| Setting | Values |
|:---|:---|
| Watch mode | `AUTO` (default): file system events, falling back to polling if they are unavailable. `POLL`: rescan on a timer only. |
| Poll interval | Seconds, at least `60`, default `300`. Used by `POLL` and as the fallback in `AUTO`. |

The library's health panel reports which mechanism is running (`INOTIFY`, `POLL`, or `OFF`) and, when it fell back, why:

| Reason | Meaning |
|:---|:---|
| `INOTIFY_LIMIT` | The host ran out of inotify watches |
| `UNSUPPORTED_FS` | The file system does not deliver change events |
| `WATCHER_ERROR` | The event watcher failed |
| `MASS_DISAPPEARANCE` | The safety guard below stopped applying changes |

### Linux inotify limit

`AUTO` uses inotify on Linux, which allows a limited number of watches per user, set on the **host** (a container cannot raise it). Every folder in the library needs one watch, so a large library can hit the limit; BookShop then falls back to polling and shows `INOTIFY_LIMIT`. To raise the limit on the Docker host:

```bash
sudo sysctl fs.inotify.max_user_watches=524288
# persist across reboots
echo "fs.inotify.max_user_watches=524288" | sudo tee /etc/sysctl.d/99-inotify.conf
```

### Network shares and Docker Desktop: use `POLL`

File system events are not reliable on NFS, SMB, or bind mounts under Docker Desktop. Set **Watch mode** to `POLL` for libraries stored there.

### Safety guard

A folder that suddenly looks empty is more often a dropped mount than a deliberate delete. If, in one window of changes, at least 25% of a library's known files **and** at least 50 files disappear, or every remaining known file of the library disappears (so a small library cannot be emptied unnoticed), or the library folder itself is missing or unreadable, BookShop applies nothing and reports `MASS_DISAPPEARANCE`. It stays that way until a full scan of the library completes successfully.

> **Note:** if a file comes back after its book was purged, it is added again as a **new book**. Reading status, edits, and shelves of the purged book are not restored.

---

## 🗜️ Books in ZIP archives

A library can index books that live inside `.zip` files, such as `fiction/collection.zip`. Each supported book in a zip becomes a normal book with its own metadata and cover, and downloads, OPDS and the reader stream it straight out of the zip on demand.

### Turn it on or off

The option is per library: **Scan inside ZIP archives** in the library form.

- Libraries that existed before the upgrade have it **off**, so nothing changes for them until you opt in.
- When you create a library in the UI it is **pre-checked**.
- Turning it **off** asks for confirmation and, at the next scan, hides the zipped books from the library. Nothing is deleted.
- Turning it **on** again restores those books with their history (reading status, edits, shelves).
- It also works for a library that holds nothing but zips.
- After you save a change, the form offers **Scan now** so it takes effect straight away; otherwise it applies at the next scan.

### What is kept, and what never is

| Kept | Never kept |
|:---|:---|
| Metadata rows and covers in the database | An extracted copy of any book file |
| The zip's path, size, modified time and entry list | Anything written under the library folder |

The zip itself is never modified or deleted by BookShop. Entries are streamed on demand; a large deflated entry may use an unlinked temporary file (see the limits below), which disappears as soon as it is closed.

### What is supported

Only `.zip` containers are read. These are skipped and counted in the library's health panel:

- other containers (`.7z`, `.rar`, `.tar`)
- zips nested inside a zip
- encrypted entries
- entries compressed with anything other than Store or Deflate

Unsafe entry names (path traversal, absolute paths), symlinks, duplicate names and entries over the compression-ratio guard are skipped the same way.

An **image-only zip** is treated as one comic (CBX) when comics are allowed in the library, instead of one book per image. A comic zip is a normal file, so it can be deleted like any other (see below).

FB2 books now decode `windows-1252` and `ISO-8859-1` text, so titles and authors in those encodings read correctly, in zips and as loose files.

### Limits

These are fixed in code and have no settings:

| Limit | Value |
|:---|:---|
| Entries read per zip | 10,000; a zip with more is `Unreadable` (`TOO_MANY_ENTRIES`) |
| Time to index one zip | 30 seconds, then `Unreadable` (`TIMEOUT`) |
| Entry name | 1,024 bytes and 32 path segments at most; longer names are skipped |
| Compression ratio | An entry that expands to more than 1 MiB and more than 100 times its compressed size is skipped (and a download that exceeds it while inflating is aborted) |
| In-memory inflate | A deflated entry up to 16 MiB is inflated in memory; a larger one goes to an unlinked temporary file in the data directory |
| Concurrent deflated downloads | 8 at once; the ninth gets `503` with `Retry-After: 2`. Stored (uncompressed) entries and loose files never take a slot |

**Slow clients:** a deflated download holds one of the 8 slots, an open file handle on the zip and an inflater until the client finishes reading, so a very slow reader can occupy a slot for a long time. There is no per-client cap; the existing HTTP server timeouts and the process's file-descriptor limit bound it. Stored entries and loose files are not limited by the slots, but each open download still holds a file handle.

**Range requests on large deflated entries:** a deflated entry cannot be seeked, so a Range request re-inflates from the start of the entry up to the requested bytes. That costs CPU on every such request. If you have large books in zips, store them uncompressed (`zip -0`) so they can be served directly.

### Unreadable zips

A zip that cannot be read right now (corrupt, too many entries, timeout, I/O error) is **never treated as gone**. Its books stay in the library and the zip is listed as `Unreadable` with its reason. It is retried on the next scan, so a flaky network share cannot empty a library.

### Library health

The library's health panel has a **ZIP archives** block with the counts of archives, unreadable archives, skipped entries and encrypted entries. Open **Show archive details** for the per-archive table (path, status, reason, skipped, encrypted). The reasons are `CORRUPT`, `TOO_MANY_ENTRIES`, `TIMEOUT` and `IO_ERROR`.

### Deleting

| Action | Book in a zip | Comic zip or loose file |
|:---|:---|:---|
| **Delete book**, with "Also delete the files from disk" unticked | Works; the book row goes, the zip is untouched. The next scan finds the entry again | Works |
| **Delete book and files** (the box ticked, `deleteFiles=true`) | Refused with `409` `ARCHIVE_ENTRY_NOT_DELETABLE`; the box is disabled in the dialog and nothing is deleted (the zip is shared with other books) | Works |

### Safe mode

Zip support works fully with `READ_ONLY_STORAGE=true`: it only reads the zip and never writes under the library.

---

## 📚 Duplicate books

BookShop can find books that look like duplicates (the same title and authors, or the same ISBN-13), for example an EPUB and a PDF of one book, or a loose file and a copy inside a zip. You review the groups first and nothing happens until you confirm.

### What is detected

- Two books match when they share a valid ISBN-13 (an ISBN-10 is converted), or an equal normalized title **and** author list. A title alone never matches.
- Each group is **High** or **Low** confidence. Low groups (for example a matching ISBN with a different title, or a very short title) are never pre-selected.
- BookShop suggests which copy to keep: preferred format, no DRM, most complete metadata, a loose file over a zip entry, then the larger and older file.

### Review before hide

Managers (administrators, or users with library management on that library) open **Duplicates** for a library. The **Candidates**, **Hidden** and **Dismissed** tabs show each group side by side. Pick the keeper, then **Hide extras**; a confirmation states how many books will be hidden. **Not duplicates** dismisses a group so it is not suggested again.

### Nothing is deleted or merged

Hiding only removes the extra copies from lists, search, counts and OPDS feeds. Their files, metadata and reading status stay where they are, and the kept book shows "N other copies". Merging two books into one is not part of this release.

### Reversible

- **Unhide** brings a copy back, **Make keeper** swaps which copy is shown, and a dismissal can be undone from the Dismissed tab.
- Every hide, unhide, keeper change and dismissal is written to the audit log.
- Users who can see the kept book can still download a hidden copy's file from its copies list (needs download permission; OPDS never serves hidden copies).

### `bookCount` vs `fileCount`

In the library health panel, **`bookCount`** counts visible books only: hidden copies are excluded. **`fileCount`** is the number of files BookShop indexed and still includes the files of hidden copies, because they stay on disk. A library with 112 books of which 12 are hidden copies shows `bookCount` 100, while `fileCount` still counts all 112 books' files. The panel also shows the number of candidate groups and hidden books.

### If the kept book disappears

When the kept book is deleted, purged, or its file vanishes, BookShop promotes the best remaining hidden copy to a visible book and repoints the others to it, so you never lose the title from the library. This is recorded in the audit log as a system action (`KEEPER_LOST`). If no copy remains, the others stay hidden.

---

## 🔍 Metadata enrichment & privacy

BookShop can look up descriptions, covers, series, ISBNs and more from two public providers, **Open Library** and **Google Books**, and merge them into your books. Nothing is sent anywhere until an editor fetches metadata for a book, someone starts a bulk refresh, or an administrator turns on automatic enrichment. There is no telemetry.

### What leaves your server, and when

| Trigger | Sent to the providers | Host |
|:---|:---|:---|
| **Fetch metadata** on a book, or a bulk **Refresh metadata** run | The book's **title, authors and ISBN** (you can override them in the dialog), or the id the provider gave the book earlier | `openlibrary.org`, `www.googleapis.com` |
| Applying a candidate cover, or a refresh that fills an empty or generated cover | A cover image download by the server | `covers.openlibrary.org` (redirects to `archive.org`), `books.google.com`, `books.googleusercontent.com` |
| **Automatic enrichment** of new books (off by default, see below) | The same title, authors and ISBN query for each new book | as above |

Your file contents, file names, paths, shelves, reading data and account details are never sent. Every request carries a `User-Agent` of the form `BookShop/<version> (+https://github.com/bookshop-app/bookshop; self-hosted)`, which Open Library asks clients to send. It contains no per-install identifier.

**Candidate cover previews load from the provider's host, in your browser.** The Fetch metadata dialog shows each candidate's cover with a plain `<img>` pointing at the provider's image URL (only `https` URLs on the provider hosts above, with `referrerpolicy="no-referrer"`). So the browser of the person using the dialog contacts the provider host directly and the provider sees that browser's IP address. Applying the cover re-downloads it **on the server**; the preview is never reused. If that is not acceptable, do not open the Fetch metadata dialog, or block those hosts at your network edge: the dialog then shows a placeholder instead of the preview and everything else still works.

### Proxies

Provider API calls and provider cover downloads **honour** the standard `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` environment variables of the BookShop container. The **Cover > From URL** action (the user pastes an image address) deliberately **ignores** them: it connects directly through an address guard that refuses loopback, private and link-local targets, and a proxy would bypass that check. The browser previews above use the browser's own proxy settings, not the server's.

### Quotas and keys

| Provider | Default rate limit | Notes |
|:---|:---|:---|
| Open Library | 1 request/s | Its terms ask for an identifying `User-Agent`, which BookShop sends. The API is not meant as a bulk data backend: for a large initial import, use the [Open Library data dumps](https://openlibrary.org/developers/dumps) instead of refreshing thousands of books. |
| Google Books | 2 requests/s | Works without a key but the keyless quota is low and throttles quickly. For bulk runs, create a free Google Cloud API key (the documented project quota is about 1,000 queries per day) and enter it in **Settings > Metadata**. |

Rates are configurable per provider from 0.1 to 10 requests/s. A `429` or repeated failures open a circuit breaker for that provider for a few minutes while the other provider keeps working; if every enabled provider is unavailable for several waits in a row, a bulk run finishes its remaining books as `PROVIDER_UNAVAILABLE` instead of hanging. Quota numbers are third-party figures that can change; check the providers' pages before large runs.

**The Google Books API key is write-only and stored in plaintext.** The API never returns it (only whether one is set), it is kept out of logs and audit entries, but it sits unencrypted in the database. Anyone who can read the database or its backups can read the key, so protect those, and use a key restricted to the Books API.

### Settings (administrators)

**Settings > Metadata** (admin only) holds the provider switches, rate limits and key, the **field priority** (which provider wins per field group), the **auto-apply threshold** (default 80, the match score at which a refresh applies a result without review) and the **default mode**: `FILL_GAPS` (default, only empty fields) or `OVERWRITE`. It also shows provider health (status, breaker state).

**`autoEnrichNewBooks` is off by default.** When an administrator turns it on, newly scanned books are queried against the providers in the background (a `METADATA_AUTO_ENRICH` task). Leave it off if you do not want any lookups unless a person asks for one.

### Locks, provenance and review

Every metadata field shows where its value came from: **From file** (embedded in the book), **Edited** (typed by a person), **Generated** (for example a generated cover) or **From provider** (Open Library or Google Books, with the match percentage). A person can **lock** a field. Locked fields are never changed by a refresh or a rescan, in either mode. **Fill gaps** only fills empty fields and never replaces edited or embedded values; **Overwrite** replaces unlocked values. Embedded or edited covers are not replaced by an automatic provider cover.

A bulk **Refresh metadata** run can apply results automatically at or above the threshold, or put every proposal in the **review queue** (`/metadata/review`), where you approve or reject per field or per book, or **Approve all** above a score. A refresh interrupted by a restart continues where it stopped.

**Bulk edit** changes the same fields on up to **500 books** per request, all or nothing, and is audited without recording the values.

### Permissions

| Permission | Allows |
|:---|:---|
| `CAN_EDIT_METADATA` | Edit one book's metadata, locks and cover; fetch candidates and apply them |
| `CAN_BULK_EDIT` | Bulk edit |
| `CAN_BULK_METADATA_REFRESH` | Start bulk refreshes and use the review queue |
| Administrator | Provider settings, the API key and provider status |

### Language

Each user can switch the interface between **English** and **Deutsch** under **Account > Language**. The choice is stored per browser. The German translation is machine-drafted and awaits review by a native speaker, so expect rough wording.

### Testing variables

For tests and local stubs only. Each is optional and defaults to the real host; they are not needed in normal operation.

| Variable | Default |
|:---|:---|
| `OPENLIBRARY_BASE_URL` | `https://openlibrary.org` |
| `OPENLIBRARY_COVERS_BASE_URL` | `https://covers.openlibrary.org` |
| `GOOGLEBOOKS_BASE_URL` | `https://www.googleapis.com` |

For the full list of endpoints, fields and error codes see [`api-structure.md`](api-structure.md). To check a build against the real providers, follow [`specs/004-metadata/quickstart.md`](specs/004-metadata/quickstart.md).

---

## 📱 Connect an e-reader (OPDS)

BookShop serves an OPDS 1.2 catalog so e-reader apps (KOReader, Foliate, Moon+ Reader and similar) can browse, search and download your books. Progress sync is not part of this; Kobo sync and KOReader progress sync are planned.

Every registered user can use the catalog; there is nothing to enable or grant. Downloading files from the catalog still needs the **Download** permission (`CAN_DOWNLOAD`).

In your reader app, add a catalog with this URL and sign in with your normal BookShop username and password (HTTP Basic):

```text
https://your-host/opds/
```

The same URL is shown on the **Account** page with a copy button. Changing your password takes effect for the catalog immediately.

**Use HTTPS.** HTTP Basic sends your username and login password with every request; over plain HTTP they are readable by anyone on the network. Put BookShop behind HTTPS before using OPDS outside your home network.

**Sub-path deployments are not supported.** Serve BookShop at the root of its host (`https://books.example.com`), not under a path such as `https://example.com/books`.

**Known limit.** After 10 wrong credentials within a minute, either from one IP address or for one username, OPDS access for that address or username is temporarily blocked (`429`, retry after 60 seconds). The web login is unaffected.

---

## 🔒 DRM

BookShop detects DRM-protected files and marks them with a DRM badge. Downloads are unchanged, and BookShop never decrypts, removes, or works around DRM.

---

## 🛠️ Development

See [CONTRIBUTING.md](CONTRIBUTING.md). Integration tests need a real PostgreSQL; get a throwaway one with `eval "$(scripts/test-db.sh)"` (see [Running the tests](CONTRIBUTING.md#running-the-tests)). Never point the tests at a database you care about.

### Building multi-arch images locally

CI builds `linux/amd64` and `linux/arm64` with `docker/setup-qemu-action` and `docker/setup-buildx-action` (see `.github/workflows/release.yml`). To do the same locally, the arm64 runtime stage's `apk add` runs under emulation, so you need qemu binfmt handlers and a `docker-container` buildx builder. Without them, `docker buildx build --platform linux/amd64,linux/arm64 .` fails with `exec /bin/sh: exec format error`.

```bash
docker run --privileged --rm tonistiigi/binfmt --install arm64
docker buildx create --use
docker buildx build --platform linux/amd64,linux/arm64 .
```



