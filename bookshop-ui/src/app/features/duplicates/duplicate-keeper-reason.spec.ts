import { describe, expect, it } from 'vitest';

import type { DuplicateGroup, DuplicateMember } from '../../core/api/duplicates.types';
import { keeperReasons } from './duplicate-keeper-reason';

function m(id: number, over: Partial<DuplicateMember> = {}): DuplicateMember {
  return {
    bookId: id,
    title: 'T',
    authors: [],
    seriesNumber: null,
    language: null,
    fileType: 'EPUB',
    sizeBytes: 1000,
    inArchive: false,
    archiveName: null,
    drm: false,
    isbn13: null,
    reasons: [],
    differentIsbn: false,
    hidden: false,
    readStatusCount: 0,
    coverUrl: null,
    ...over,
  };
}

const g = (members: DuplicateMember[], suggestedKeeperId = 1): DuplicateGroup => ({
  id: 'g',
  confidence: 'HIGH',
  suggestedKeeperId,
  keeperId: null,
  keeperDeleted: false,
  members,
  hiddenCount: 0,
});

describe('keeperReasons', () => {
  it('lists every distinguishing rule in order', () => {
    const group = g([
      m(1, { sizeBytes: 5000 }),
      m(2, { drm: true, inArchive: true, sizeBytes: 10 }),
    ]);
    expect(keeperReasons(group)).toEqual(['noDrm', 'looseFile', 'largestFile']);
  });

  it('claims nothing when attributes are tied', () => {
    expect(keeperReasons(g([m(1), m(2)]))).toEqual([]);
  });

  it('does not claim no-DRM when every copy is DRM-free or the keeper has DRM', () => {
    expect(keeperReasons(g([m(1), m(2)]))).not.toContain('noDrm');
    expect(keeperReasons(g([m(1, { drm: true }), m(2, { drm: true })]))).toEqual([]);
    expect(keeperReasons(g([m(1, { drm: true }), m(2)]))).not.toContain('noDrm');
  });

  it('claims largest only when bigger than all others', () => {
    const group = g([m(1, { sizeBytes: 500 }), m(2, { sizeBytes: 100 }), m(3, { sizeBytes: 900 })]);
    expect(keeperReasons(group)).toEqual([]);
    expect(keeperReasons(g([m(1, { sizeBytes: 900 }), m(2, { sizeBytes: 100 })]))).toEqual([
      'largestFile',
    ]);
  });

  it('claims loose file only against an archive entry', () => {
    expect(keeperReasons(g([m(1), m(2, { inArchive: true })]))).toEqual(['looseFile']);
    expect(keeperReasons(g([m(1, { inArchive: true }), m(2)]))).toEqual([]);
  });

  it('returns nothing for a single copy or an unknown suggestion', () => {
    expect(keeperReasons(g([m(1)]))).toEqual([]);
    expect(keeperReasons(g([m(2), m(3)], 1))).toEqual([]);
  });
});
