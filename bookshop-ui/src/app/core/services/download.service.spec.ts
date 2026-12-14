import { describe, expect, it } from 'vitest';

import { filename } from './download.service';

describe('filename', () => {
  it('prefers the RFC 5987 form, which is the one that survives non-ASCII', () => {
    const header = 'attachment; filename="Bronte.epub"; filename*=UTF-8\'\'Bront%C3%AB.epub';
    expect(filename(header)).toBe('Brontë.epub');
  });

  it('falls back to the plain form', () => {
    expect(filename('attachment; filename="Dune.epub"')).toBe('Dune.epub');
  });

  it('returns null when the header is absent or unparsable', () => {
    expect(filename(null)).toBeNull();
    expect(filename('attachment')).toBeNull();
  });

  it('falls back when the encoded form is malformed rather than throwing', () => {
    expect(filename('attachment; filename="ok.epub"; filename*=UTF-8\'\'%E0%A4%A')).toBe('ok.epub');
  });
});
