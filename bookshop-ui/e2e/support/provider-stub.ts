/**
 * Fixture-backed stand-in for Open Library and Google Books (feature 004,
 * research R-17). Loopback only: it dials nothing and serves canned JSON from
 * `provider-fixtures/`, so the suite never touches the real providers.
 *
 * Started by `playwright.config.ts` as a `webServer` (Node runs the .ts file
 * directly, so this uses erasable TypeScript only):
 *
 *   node provider-stub.ts <port> <fixtures-dir>
 *
 * The binary under test is pointed here through OPENLIBRARY_BASE_URL,
 * OPENLIBRARY_COVERS_BASE_URL and GOOGLEBOOKS_BASE_URL. One host serves all
 * three; the paths do not overlap.
 *
 * A spec simulates a provider outage with
 *   POST /__control/<openlibrary|googlebooks>?mode=down   (every call -> 503)
 *   POST /__control/<openlibrary|googlebooks>?mode=up
 */
import { readFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { join } from 'node:path';

const port = Number(process.argv[2]);
const dir = process.argv[3];

const down = { openlibrary: false, googlebooks: false };

// A 1x1 PNG for the covers host; the fixtures carry no cover ids, so it is only
// there so the host answers like the real one.
const PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
);

function fixture(name: string): string {
  return readFileSync(join(dir, name), 'utf8');
}

const server = createServer((req, res) => {
  const url = new URL(req.url ?? '/', 'http://stub');
  const path = url.pathname;

  const send = (status: number, body: string | Buffer, type = 'application/json') => {
    res.writeHead(status, { 'Content-Type': type });
    res.end(body);
  };
  const json = (name: string) => send(200, fixture(name));
  const notFound = () => send(404, '{"error":"not found"}');

  if (path === '/__health') return send(200, 'ok', 'text/plain');

  const control = /^\/__control\/(openlibrary|googlebooks)$/.exec(path);
  if (control) {
    down[control[1] as keyof typeof down] = url.searchParams.get('mode') === 'down';
    return send(200, JSON.stringify(down));
  }

  // Google Books: /books/v1/volumes[?q=...] and /books/v1/volumes/{id}.
  if (path.startsWith('/books/v1/')) {
    if (down.googlebooks) return send(503, '{"error":{"code":503,"message":"stub down"}}');
    if (path === '/books/v1/volumes') return json('googlebooks/volumes.json');
    const volume = /^\/books\/v1\/volumes\/([A-Za-z0-9_-]+)$/.exec(path);
    if (volume) {
      return volume[1] === 'tcoStubVol01'
        ? json('googlebooks/volume_tcoStubVol01.json')
        : notFound();
    }
    return notFound();
  }

  // Open Library covers host.
  if (path.startsWith('/b/id/')) {
    if (down.openlibrary) return send(503, '{}');
    return send(200, PNG, 'image/png');
  }

  // Open Library API.
  if (down.openlibrary) return send(503, '{"error":"stub down"}');
  if (path === '/search.json') return json('openlibrary/search.json');
  if (path === '/isbn/9780306406157.json') {
    // Like the real service: a redirect to the edition record.
    res.writeHead(302, { Location: '/books/OL900001M.json' });
    return res.end();
  }
  if (path === '/books/OL900001M.json') return json('openlibrary/edition_OL900001M.json');
  if (path === '/works/OL900001W.json') return json('openlibrary/work_OL900001W.json');
  if (path === '/authors/OL900001A.json') return json('openlibrary/author_OL900001A.json');
  return notFound();
});

server.listen(port, '127.0.0.1');
for (const signal of ['SIGINT', 'SIGTERM'] as const) {
  process.on(signal, () => server.close(() => process.exit(0)));
}
