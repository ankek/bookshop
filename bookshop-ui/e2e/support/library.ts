import { copyFileSync, mkdirSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';

import { pdf } from './pdf';
import { type ZipEntry, zip } from './zip';

/**
 * The fixture library the end-to-end run scans.
 *
 * These are real EPUB, PDF, and CBZ containers, not stubs: the run exercises
 * the actual extractors, so a regression in cover extraction or in ComicInfo
 * parsing fails here rather than on a reader's shelf.
 *
 * The names are load-bearing. `Dune.epub` and `dune.pdf` sit in one folder
 * with differing case so the scan asserts AUTO_DETECT's case-insensitive
 * grouping — the rule inherited from MariaDB, whose loss would show up as
 * duplicates across a whole migrated library.
 */
export const FICTION = 'fiction';
export const COMICS = 'comics';

export const BOOKS = {
  dune: {
    title: 'Dune',
    subtitle: 'A Novel of Arrakis',
    author: 'Frank Herbert',
    series: 'Dune Chronicles',
    publisher: 'Chilton Books',
    description: 'A desert planet, a noble house, and a spice worth more than water.',
  },
  messiah: {
    title: 'Dune Messiah',
    author: 'Frank Herbert',
    series: 'Dune Chronicles',
  },
  sandman: {
    title: 'Preludes and Nocturnes',
    series: 'The Sandman',
    writer: 'Neil Gaiman',
    publisher: 'DC Comics',
  },
  // The formats below are copied from the production extractors' own fixtures
  // (bookshop-api/internal/format/testdata), so they are known to parse.
  fb2: {
    title: 'Test Book One',
    author: 'Fixture Q. Author',
    file: 'Test Book One.fb2',
    hasCover: true,
  },
  mobi: {
    title: 'Test Book Two',
    author: 'Fixture Author',
    file: 'Test Book Two.mobi',
    hasCover: false,
  },
  cb7: {
    title: 'Test Comic One',
    author: 'Fixture Author',
    file: 'Test Comic One.cb7',
    hasCover: true,
  },
  drm: {
    title: 'DRM Content Epub',
    author: 'Fixture Author',
    file: 'DRM Content Epub.epub',
    hasCover: false,
  },
} as const;

/** Files on disk: Dune.epub, dune.pdf, Dune Messiah.epub, Sandman 01.cbz, plus the four above. */
export const EXPECTED_FILE_COUNT = 8;

/** Books the scan is expected to produce, so a count assertion has a name. */
export const EXPECTED_BOOK_COUNT = 7;

const FORMAT_TESTDATA = join(
  __dirname,
  '..',
  '..',
  '..',
  'bookshop-api',
  'internal',
  'format',
  'testdata',
);

/** A 1×1 PNG. The server reads its dimensions and stores the bytes as-is. */
const COVER = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
);

/** Writes the fixture tree under `root`, which must already exist. */
export function writeLibrary(root: string): void {
  write(root, join(FICTION, 'Dune.epub'), epub(BOOKS.dune, { seriesIndex: 1, cover: true }));

  // Same work, second format, deliberately lower-cased: one book, two files.
  write(
    root,
    join(FICTION, 'dune.pdf'),
    pdf({ title: BOOKS.dune.title, author: BOOKS.dune.author, producer: 'BookShop end-to-end' }),
  );

  write(
    root,
    join(FICTION, 'Dune Messiah.epub'),
    epub(BOOKS.messiah, { seriesIndex: 2, cover: false }),
  );

  write(root, join(COMICS, 'Sandman 01.cbz'), cbz());

  copyFixture(root, join(FICTION, BOOKS.fb2.file), 'fb2/test-book-one.fb2');
  copyFixture(root, join(FICTION, BOOKS.mobi.file), 'mobi/test-book-two.mobi');
  copyFixture(root, join(COMICS, BOOKS.cb7.file), 'cb7/test-comic-one.cb7');
  copyFixture(root, join(FICTION, BOOKS.drm.file), 'drm/epub-content-encrypted.epub');
}

function copyFixture(root: string, subPath: string, testdataPath: string): void {
  const target = join(root, subPath);
  mkdirSync(dirname(target), { recursive: true });
  copyFileSync(join(FORMAT_TESTDATA, testdataPath), target);
}

/**
 * Writes one extra EPUB under `root` at runtime, for specs that need a file to
 * appear while the server is running. Returns the absolute path.
 */
export function writeExtraEpub(root: string, subPath: string, title: string): string {
  write(
    root,
    subPath,
    epub(
      { title, author: 'Watch Author', series: 'Watch Series' },
      { seriesIndex: 1, cover: false },
    ),
  );
  return join(root, subPath);
}

function write(root: string, subPath: string, body: Buffer): void {
  const target = join(root, subPath);
  mkdirSync(dirname(target), { recursive: true });
  writeFileSync(target, body);
}

interface Work {
  readonly title: string;
  readonly subtitle?: string;
  readonly author: string;
  readonly series: string;
  readonly publisher?: string;
  readonly description?: string;
}

function epub(work: Work, opts: { seriesIndex: number; cover: boolean }): Buffer {
  const meta = [
    `<dc:title>${work.title}</dc:title>`,
    work.subtitle ? `<dc:title>${work.subtitle}</dc:title>` : '',
    `<dc:creator>${work.author}</dc:creator>`,
    work.description ? `<dc:description>${work.description}</dc:description>` : '',
    work.publisher ? `<dc:publisher>${work.publisher}</dc:publisher>` : '',
    '<dc:date>1965-08-01</dc:date>',
    '<dc:language>en</dc:language>',
    '<dc:subject>Science Fiction</dc:subject>',
    `<meta name="calibre:series" content="${work.series}"/>`,
    `<meta name="calibre:series_index" content="${opts.seriesIndex}"/>`,
    opts.cover ? '<meta name="cover" content="cover-img"/>' : '',
  ]
    .filter(Boolean)
    .join('\n    ');

  const manifest = opts.cover
    ? '<item id="cover-img" href="images/cover.png" media-type="image/png"/>'
    : '';

  const opf = `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    ${meta}
  </metadata>
  <manifest>${manifest}</manifest>
</package>`;

  const entries: ZipEntry[] = [
    // The mimetype entry must come first and be stored uncompressed.
    { name: 'mimetype', body: 'application/epub+zip' },
    {
      name: 'META-INF/container.xml',
      body: `<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>`,
    },
    { name: 'OEBPS/content.opf', body: opf },
  ];

  if (opts.cover) {
    entries.push({ name: 'OEBPS/images/cover.png', body: COVER });
  }

  return zip(entries);
}

function cbz(): Buffer {
  const comicInfo = `<?xml version="1.0"?>
<ComicInfo>
  <Title>${BOOKS.sandman.title}</Title>
  <Series>${BOOKS.sandman.series}</Series>
  <Number>1</Number>
  <Writer>${BOOKS.sandman.writer}</Writer>
  <Publisher>${BOOKS.sandman.publisher}</Publisher>
  <Year>1989</Year>
  <LanguageISO>en</LanguageISO>
</ComicInfo>`;

  return zip([
    { name: 'ComicInfo.xml', body: comicInfo },
    { name: '001.png', body: COVER },
    { name: '002.png', body: COVER },
    { name: '003.png', body: COVER },
  ]);
}
