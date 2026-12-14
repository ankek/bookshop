import { provideHttpClient } from '@angular/common/http';
import { provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { ActivatedRoute, Router, provideRouter } from '@angular/router';
import { of } from 'rxjs';
import { describe, expect, it, vi } from 'vitest';

import { toParams } from '../../core/api/api';

import {
  BookListPage,
  READ_STATUSES,
  parseMatchScoreMax,
  parseReadStatus,
  toQuery,
} from './book-list.page';

describe('toQuery', () => {
  it('defaults to the first page and a title sort', () => {
    const query = toQuery({});

    expect(query.page).toBe(0);
    expect(query.sort).toBe('title,asc');
    expect(query.size).toBeGreaterThan(0);
  });

  it('lifts a single filter value into the array the API expects', () => {
    expect(toQuery({ author: 'Frank Herbert' }).author).toEqual(['Frank Herbert']);
    expect(toQuery({ libraryId: '3' }).libraryId).toEqual([3]);
  });

  it('keeps repeated values, which OR within a kind', () => {
    expect(toQuery({ format: ['EPUB', 'PDF'] }).format).toEqual(['EPUB', 'PDF']);
  });

  it('falls back to the default sort for a field outside the whitelist', () => {
    // The server answers 400 INVALID_SORT_FIELD (§4); a hand-edited URL should
    // degrade to a working page rather than an error screen.
    expect(toQuery({ sort: 'password,asc' }).sort).toBe('title,asc');
    expect(toQuery({ sort: 'addedAt,desc' }).sort).toBe('addedAt,desc');
  });

  it('omits absent filters entirely', () => {
    const query = toQuery({ search: '' });

    expect(query.search).toBeUndefined();
    expect(query.author).toBeUndefined();
  });

  describe('match confidence', () => {
    it('accepts the metadataMatchScore sort field', () => {
      expect(toQuery({ sort: 'metadataMatchScore,asc' }).sort).toBe('metadataMatchScore,asc');
      expect(toQuery({ sort: 'metadataMatchScore,desc' }).sort).toBe('metadataMatchScore,desc');
    });

    it('maps the low-confidence filter to matchScoreMax=59 and drops anything else', () => {
      expect(toQuery({ matchScoreMax: '59' }).matchScoreMax).toBe(59);
      expect(toQuery({}).matchScoreMax).toBeUndefined();
      expect(parseMatchScoreMax('100')).toBeUndefined();
      expect(parseMatchScoreMax('abc')).toBeUndefined();
    });

    it('carries matchScoreMax on the wire, including 0-safe omission when absent', () => {
      expect(toParams({ ...toQuery({ matchScoreMax: '59' }) }).get('matchScoreMax')).toBe('59');
      expect(toParams({ ...toQuery({}) }).has('matchScoreMax')).toBe(false);
    });
  });

  describe('readStatus', () => {
    it('reads a repeated readStatus param into the request query', () => {
      expect(toQuery({ readStatus: ['READ', 'READING'] }).readStatus).toEqual(['READING', 'READ']);
      expect(toQuery({ readStatus: 'UNREAD' }).readStatus).toEqual(['UNREAD']);
    });

    it('ignores invalid and wrong-case values', () => {
      expect(toQuery({ readStatus: ['read', 'BOGUS', 'READ'] }).readStatus).toEqual(['READ']);
      expect(toQuery({ readStatus: 'read' }).readStatus).toBeUndefined();
      expect(parseReadStatus(undefined)).toEqual([]);
    });

    it('omits readStatus when absent', () => {
      expect(toQuery({}).readStatus).toBeUndefined();
    });

    it('carries repeated params on the wire', () => {
      const params = toParams({ ...toQuery({ readStatus: ['READ', 'UNREAD'] }) });
      expect(params.getAll('readStatus')).toEqual(['UNREAD', 'READ']);
    });

    it('ignores unknown params', () => {
      const query = toQuery({ readStatus: 'READ', bogus: 'x' }) as Record<string, unknown>;
      expect(query['bogus']).toBeUndefined();
      expect(READ_STATUSES).toEqual(['UNREAD', 'READING', 'READ']);
    });
  });

  describe('toggling a chip', () => {
    async function setup(queryParams: Record<string, string | string[]>) {
      await TestBed.configureTestingModule({
        providers: [
          provideRouter([]),
          provideHttpClient(),
          provideHttpClientTesting(),
          { provide: ActivatedRoute, useValue: { queryParams: of(queryParams) } },
        ],
      }).compileComponents();
      const router = TestBed.inject(Router);
      const navigate = vi.spyOn(router, 'navigate').mockResolvedValue(true);
      const page = TestBed.runInInjectionContext(() => new BookListPage());
      return { page, navigate };
    }

    it('adds a status to the URL and resets the page', async () => {
      const { page, navigate } = await setup({ readStatus: 'READ', page: '3' });
      page.toggleReadStatus('UNREAD');
      expect(navigate.mock.calls[0][1]?.queryParams).toEqual({
        readStatus: ['UNREAD', 'READ'],
        page: null,
      });
    });

    it('removes the last status by clearing the param', async () => {
      const { page, navigate } = await setup({ readStatus: 'READ' });
      page.toggleReadStatus('READ');
      expect(navigate.mock.calls[0][1]?.queryParams).toEqual({ readStatus: null, page: null });
    });
  });

  describe('low confidence chip', () => {
    async function setup(queryParams: Record<string, string>) {
      await TestBed.configureTestingModule({
        providers: [
          provideRouter([]),
          provideHttpClient(),
          provideHttpClientTesting(),
          { provide: ActivatedRoute, useValue: { queryParams: of(queryParams) } },
        ],
      }).compileComponents();
      const router = TestBed.inject(Router);
      const navigate = vi.spyOn(router, 'navigate').mockResolvedValue(true);
      const page = TestBed.runInInjectionContext(() => new BookListPage());
      return { page, navigate };
    }

    it('turns the filter on with matchScoreMax=59 and resets the page', async () => {
      const { page, navigate } = await setup({ page: '2' });
      expect(page.lowConfidence()).toBe(false);
      page.toggleLowConfidence();
      expect(navigate.mock.calls[0][1]?.queryParams).toEqual({ matchScoreMax: 59, page: null });
    });

    it('turns the filter off by clearing the param', async () => {
      const { page, navigate } = await setup({ matchScoreMax: '59' });
      expect(page.lowConfidence()).toBe(true);
      expect(page.hasFilters()).toBe(true);
      page.toggleLowConfidence();
      expect(navigate.mock.calls[0][1]?.queryParams).toEqual({ matchScoreMax: null, page: null });
    });

    it('offers both match-score sort directions', async () => {
      const { page } = await setup({});
      const values = page.sortOptions.map((o) => o.value);
      expect(values).toContain('metadataMatchScore,asc');
      expect(values).toContain('metadataMatchScore,desc');
    });
  });
});
