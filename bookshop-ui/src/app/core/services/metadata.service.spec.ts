import { TestBed } from '@angular/core/testing';
import { Observable, of, throwError } from 'rxjs';
import { Mock, beforeEach, describe, expect, it, vi } from 'vitest';

import { Api, ApiError } from '../api/api';
import {
  METADATA_GROUPS,
  MetadataUpdateRequest,
  lockKey,
  parseProvenance,
} from '../api/metadata.types';
import { Book } from '../api/types';
import { MetadataError, MetadataService, fieldGroup, splitDetails } from './metadata.service';

const book = { id: 7, libraryId: 1 } as Book;

describe('MetadataService', () => {
  let put: Mock<(path: string, body?: unknown) => Observable<Book>>;
  let service: MetadataService;

  beforeEach(() => {
    put = vi.fn(() => of(book));
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({ providers: [{ provide: Api, useValue: { put } }] });
    service = TestBed.inject(MetadataService);
  });

  function failWith(error: unknown): unknown {
    put.mockReturnValue(throwError(() => error));
    let caught: unknown;
    service.update(7, { title: 'x' }).subscribe({ error: (e: unknown) => (caught = e) });
    return caught;
  }

  it('update() PUTs the partial request as-is and returns the book', () => {
    const request: MetadataUpdateRequest = { title: 'Dune', subtitle: null, isbnLocked: true };
    let result: Book | undefined;
    service.update(7, request).subscribe((b) => (result = b));
    expect(put).toHaveBeenCalledWith('/books/7/metadata', request);
    expect(result).toBe(book);
  });

  it('turns a VALIDATION_FAILED string array into per-field and general messages', () => {
    const caught = failWith(
      new ApiError('VALIDATION_FAILED', 'Invalid metadata', 400, [
        'isbn13: bad checksum',
        'seriesNumber: must not be negative',
        'title: must not be empty',
        'metadata: something without a field',
      ]),
    );
    expect(caught).toBeInstanceOf(MetadataError);
    expect(caught).toBeInstanceOf(ApiError);
    const error = caught as MetadataError;
    expect(error.isValidation).toBe(true);
    expect(error.status).toBe(400);
    expect(error.fieldErrors).toEqual({
      isbn13: ['bad checksum'],
      seriesNumber: ['must not be negative'],
      title: ['must not be empty'],
    });
    expect(error.generalErrors).toEqual(['metadata: something without a field']);
    expect(error.errorsFor('isbn')).toEqual(['bad checksum']);
    expect(error.errorsFor('series')).toEqual(['must not be negative']);
    expect(error.errorsFor('language')).toEqual([]);
  });

  it('keeps non-validation codes typed, with empty field errors', () => {
    const caught = failWith(new ApiError('PROVIDER_NOT_FOUND', 'Unknown provider', 404));
    expect(caught).toBeInstanceOf(MetadataError);
    expect((caught as MetadataError).code).toBe('PROVIDER_NOT_FOUND');
    expect((caught as MetadataError).isValidation).toBe(false);
    expect((caught as MetadataError).fieldErrors).toEqual({});
  });

  it('passes a non-API error through untouched', () => {
    const boom = new Error('boom');
    expect(failWith(boom)).toBe(boom);
  });
});

describe('splitDetails', () => {
  it('accepts an object keyed by field', () => {
    expect(splitDetails({ language: 'not BCP-47', authors: ['empty entry', 'too long'] })).toEqual({
      fieldErrors: { language: ['not BCP-47'], authors: ['empty entry', 'too long'] },
      generalErrors: [],
    });
  });

  it('accepts an array of {field, message}', () => {
    expect(
      splitDetails([
        { field: 'pageCount', message: 'negative' },
        { field: 'nope', message: 'stray' },
      ]),
    ).toEqual({ fieldErrors: { pageCount: ['negative'] }, generalErrors: ['stray'] });
  });

  it('treats null and junk as no details', () => {
    expect(splitDetails(null)).toEqual({ fieldErrors: {}, generalErrors: [] });
    expect(splitDetails(42)).toEqual({ fieldErrors: {}, generalErrors: [] });
  });
});

describe('fieldGroup', () => {
  it('maps value keys and lock keys to their group', () => {
    expect(fieldGroup('seriesTotal')).toBe('series');
    expect(fieldGroup('isbn10')).toBe('isbn');
    expect(fieldGroup('coverLocked')).toBe('cover');
    expect(fieldGroup('cover')).toBe('cover');
    expect(fieldGroup('allLocked')).toBeNull();
    expect(fieldGroup('fieldSources')).toBeNull();
  });
});

describe('metadata.types', () => {
  it('has the 13 groups in server wire order', () => {
    expect(METADATA_GROUPS).toEqual([
      'title',
      'subtitle',
      'authors',
      'description',
      'publisher',
      'publishedDate',
      'series',
      'isbn',
      'pageCount',
      'language',
      'categories',
      'tags',
      'cover',
    ]);
    expect(lockKey('publishedDate')).toBe('publishedDateLocked');
  });

  it('parses every provenance form', () => {
    expect(parseProvenance(null)).toBeNull();
    expect(parseProvenance('')).toBeNull();
    expect(parseProvenance('EMBEDDED')).toEqual({ kind: 'embedded', providerId: null });
    expect(parseProvenance('MANUAL')).toEqual({ kind: 'manual', providerId: null });
    expect(parseProvenance('GENERATED')).toEqual({ kind: 'generated', providerId: null });
    expect(parseProvenance('PROVIDER:openlibrary')).toEqual({
      kind: 'provider',
      providerId: 'openlibrary',
    });
    expect(parseProvenance('PROVIDER:')).toEqual({ kind: 'unknown', providerId: null });
    expect(parseProvenance('PROVIDER:a:b')).toEqual({ kind: 'unknown', providerId: null });
    expect(parseProvenance('manual')).toEqual({ kind: 'unknown', providerId: null });
  });
});

describe('MetadataService cover routes', () => {
  const updated = { bookId: 7, coverUpdatedAt: '2026-11-01T00:00:00Z' };
  let post: Mock<(path: string, body?: unknown) => Observable<unknown>>;
  let service: MetadataService;

  beforeEach(() => {
    post = vi.fn(() => of(updated));
    TestBed.resetTestingModule();
    TestBed.configureTestingModule({ providers: [{ provide: Api, useValue: { post } }] });
    service = TestBed.inject(MetadataService);
  });

  it('uploadCover() posts multipart with field "file"', () => {
    const file = new File([new Uint8Array([1, 2, 3])], 'c.png', { type: 'image/png' });
    let result: unknown;
    service.uploadCover(7, file).subscribe((r) => (result = r));
    expect(result).toEqual(updated);
    const [path, body] = post.mock.calls[0];
    expect(path).toBe('/books/7/cover');
    expect(body).toBeInstanceOf(FormData);
    expect((body as FormData).get('file')).toBeInstanceOf(File);
  });

  it('fetchCover() posts {url}', () => {
    service.fetchCover(7, 'https://example.com/c.jpg').subscribe();
    expect(post).toHaveBeenCalledWith('/books/7/cover/fetch', { url: 'https://example.com/c.jpg' });
  });

  it('generateCover() posts without a body', () => {
    service.generateCover(7).subscribe();
    expect(post).toHaveBeenCalledWith('/books/7/cover/generate');
  });

  it('rejects with a MetadataError carrying the cover code', () => {
    post.mockReturnValue(throwError(() => new ApiError('COVER_URL_FORBIDDEN', 'no', 422)));
    let caught: unknown;
    service.fetchCover(7, 'http://10.0.0.1/').subscribe({ error: (e: unknown) => (caught = e) });
    expect(caught).toBeInstanceOf(MetadataError);
    expect((caught as MetadataError).code).toBe('COVER_URL_FORBIDDEN');
  });
});
