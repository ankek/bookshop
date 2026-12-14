import { describe, expect, it } from 'vitest';

import { ApiError, toParams } from './api';

describe('toParams', () => {
  it('repeats a key per value so multi-valued filters OR within a kind', () => {
    const params = toParams({ author: ['Herbert', 'Le Guin'], language: 'en' });

    expect(params.getAll('author')).toEqual(['Herbert', 'Le Guin']);
    expect(params.get('language')).toBe('en');
  });

  it('drops empty values rather than sending a filter that matches nothing', () => {
    const params = toParams({ search: '', libraryId: null, page: undefined, size: 20 });

    expect(params.has('search')).toBe(false);
    expect(params.has('libraryId')).toBe(false);
    expect(params.has('page')).toBe(false);
    expect(params.get('size')).toBe('20');
  });

  it('keeps a zero, which is a real page number', () => {
    expect(toParams({ page: 0 }).get('page')).toBe('0');
  });

  it('drops empty entries inside an array', () => {
    expect(toParams({ format: ['EPUB', '', null] }).getAll('format')).toEqual(['EPUB']);
  });
});

describe('ApiError', () => {
  it('treats only re-authenticatable codes as auth failures', () => {
    expect(new ApiError('TOKEN_EXPIRED', 'x', 401).isAuthFailure).toBe(true);
    expect(new ApiError('REFRESH_TOKEN_INVALID', 'x', 401).isAuthFailure).toBe(true);
    // Forbidden is not fixable by signing in again: the account lacks the
    // capability, and retrying would loop.
    expect(new ApiError('FORBIDDEN', 'x', 403).isAuthFailure).toBe(false);
    expect(new ApiError('LIBRARY_ACCESS_DENIED', 'x', 403).isAuthFailure).toBe(false);
  });
});
