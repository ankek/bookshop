import { crc32, deflateRawSync } from 'node:zlib';

/**
 * A store-only ZIP writer.
 *
 * EPUB and CBZ are both ZIP containers, so the end-to-end fixtures need to
 * produce real archives — the server opens them with a real zip reader and
 * would reject anything faked. Writing the ~60 lines here rather than adding
 * an archiver dependency keeps the client's dependency tree honest: this is
 * test scaffolding, not something a reader downloads.
 *
 * Entries are stored uncompressed (method 0). That is not a shortcut: EPUB
 * requires the `mimetype` entry to be the first entry and stored, and storing
 * everything satisfies that without a special case.
 */
export interface ZipEntry {
  name: string;
  body: Buffer | string;
}

export function zip(entries: readonly ZipEntry[]): Buffer {
  return build(entries, false);
}

/**
 * Like `zip`, but every entry is deflated (method 8). The archive feature
 * (feature 005) reads books out of ZIP files on demand, and a deflated entry
 * takes a different read path from a stored one, so the fixtures need both.
 */
export function zipDeflated(entries: readonly ZipEntry[]): Buffer {
  return build(entries, true);
}

/**
 * Bytes that start like a ZIP (the local-file-header signature) and then stop
 * making sense: no central directory, no end record. The server's reader must
 * classify it as an unreadable archive, not crash and not call it a book.
 */
export function garbageZip(): Buffer {
  const head = Buffer.from([0x50, 0x4b, 0x03, 0x04]);
  const noise = Buffer.from(
    'this is not a zip archive, only a file that pretends to be one. '.repeat(8),
  );
  return Buffer.concat([head, noise]);
}

/** A tiny, valid ZIP, built from nothing, for use as a nested-archive entry. */
export function nestedZipEntry(name = 'inner/nested.zip'): ZipEntry {
  return { name, body: zip([{ name: 'readme.txt', body: 'nested archives are skipped' }]) };
}

/**
 * A minimal but real EPUB (OPF title and author, and an ISBN when given), as
 * bytes. The duplicates specs (feature 006) use the ISBN to make two files one
 * duplicate group.
 */
export function minimalEpub(title: string, author: string, isbn?: string): Buffer {
  const opf = `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>${title}</dc:title>
    <dc:creator>${author}</dc:creator>${isbn ? `\n    <dc:identifier>${isbn}</dc:identifier>` : ''}
    <dc:language>en</dc:language>
  </metadata>
  <manifest></manifest>
</package>`;
  return zip([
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
  ]);
}

function build(entries: readonly ZipEntry[], deflate: boolean): Buffer {
  const locals: Buffer[] = [];
  const central: Buffer[] = [];
  let offset = 0;

  for (const entry of entries) {
    const name = Buffer.from(entry.name, 'utf8');
    const raw = Buffer.isBuffer(entry.body) ? entry.body : Buffer.from(entry.body, 'utf8');
    const sum = crc32(raw);
    const body = deflate ? deflateRawSync(raw) : raw;

    const local = Buffer.alloc(30);
    local.writeUInt32LE(0x04034b50, 0); // local file header signature
    local.writeUInt16LE(20, 4); // version needed
    local.writeUInt16LE(0, 6); // flags
    local.writeUInt16LE(deflate ? 8 : 0, 8); // method: stored or deflated
    local.writeUInt16LE(0, 10); // modification time
    local.writeUInt16LE(0x21, 12); // modification date: 1980-01-01, so archives are byte-stable
    local.writeUInt32LE(sum, 14);
    local.writeUInt32LE(body.length, 18); // compressed size
    local.writeUInt32LE(raw.length, 22); // uncompressed size
    local.writeUInt16LE(name.length, 26);
    local.writeUInt16LE(0, 28); // extra field length

    const header = Buffer.alloc(46);
    header.writeUInt32LE(0x02014b50, 0); // central directory header signature
    header.writeUInt16LE(20, 4); // version made by
    local.copy(header, 6, 4, 30); // versions through name/extra lengths are identical
    header.writeUInt16LE(0, 32); // comment length
    header.writeUInt16LE(0, 34); // disk number
    header.writeUInt16LE(0, 36); // internal attributes
    header.writeUInt32LE(0, 38); // external attributes
    header.writeUInt32LE(offset, 42);

    locals.push(local, name, body);
    central.push(header, name);
    offset += local.length + name.length + body.length;
  }

  const directory = Buffer.concat(central);
  const end = Buffer.alloc(22);
  end.writeUInt32LE(0x06054b50, 0); // end of central directory signature
  end.writeUInt16LE(entries.length, 8);
  end.writeUInt16LE(entries.length, 10);
  end.writeUInt32LE(directory.length, 12);
  end.writeUInt32LE(offset, 16);

  return Buffer.concat([...locals, directory, end]);
}
