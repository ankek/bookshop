import { TestBed } from '@angular/core/testing';
import { of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../../core/api/api';
import {
  CandidatesResponse,
  METADATA_GROUPS,
  MetadataCandidate,
  lockKey,
} from '../../core/api/metadata.types';
import { Book } from '../../core/api/types';
import { MetadataService } from '../../core/services/metadata.service';
import {
  buildRows,
  defaultTicks,
  isPreviewableCover,
  requestFor,
} from './candidate-diff.component';
import { FetchDialog } from './fetch-dialog.component';

function makeBook(overrides: Record<string, unknown> = {}, sources: Record<string, unknown> = {}) {
  const locks = Object.fromEntries(METADATA_GROUPS.map((g) => [lockKey(g), false]));
  const src = Object.fromEntries(METADATA_GROUPS.map((g) => [g, null]));
  return {
    id: 7,
    libraryId: 1,
    metadata: {
      title: 'Dune',
      subtitle: null,
      authors: ['Frank Herbert'],
      description: null,
      publisher: 'Chilton',
      publishedDate: null,
      seriesName: null,
      seriesNumber: null,
      seriesTotal: null,
      isbn10: null,
      isbn13: null,
      pageCount: null,
      language: 'en',
      categories: [],
      tags: [],
      coverUpdatedAt: null,
      ...locks,
      allLocked: false,
      fieldSources: { ...src, ...sources },
      metadataMatchScore: null,
      externalIds: {},
      ...overrides,
    },
    files: [],
    deleted: false,
    addedAt: '2026-09-14T21:42:00Z',
    readStatus: 'UNREAD',
  } as unknown as Book;
}

function cand(overrides: Partial<MetadataCandidate> = {}, meta: Record<string, unknown> = {}) {
  return {
    provider: 'openlibrary',
    externalId: 'OL1W',
    matchScore: 88,
    coverUrl: 'https://covers.openlibrary.org/b/id/1-L.jpg',
    metadata: {
      title: 'Dune',
      subtitle: null,
      authors: ['Frank Herbert'],
      description: 'Spice.',
      publisher: 'Ace Books',
      publishedDate: '1990-09-01T00:00:00Z',
      seriesName: null,
      seriesNumber: null,
      seriesTotal: null,
      isbn10: null,
      isbn13: '9780441172719',
      pageCount: 604,
      language: 'en',
      categories: ['Fiction'],
      ...meta,
    },
    ...overrides,
  } as MetadataCandidate;
}

const RESPONSE = (candidates: MetadataCandidate[]): CandidatesResponse => ({
  bookId: 7,
  query: { isbn: null, title: 'Dune', authors: ['Frank Herbert'] },
  providers: [
    { id: 'openlibrary', status: 'OK', error: null },
    { id: 'googlebooks', status: 'UNAVAILABLE', error: 'timeout' },
  ],
  candidates,
});

describe('candidate diff helpers', () => {
  it('ticks empty current fields and leaves differing non-empty ones unticked', () => {
    const rows = buildRows(makeBook().metadata, cand());
    const ticks = defaultTicks(rows);
    expect(ticks['description']).toBe(true); // empty current
    expect(ticks['pageCount']).toBe(true);
    expect(ticks['publisher']).toBe(false); // Chilton vs Ace Books
    expect('title' in ticks).toBe(false); // identical: no tick at all
    expect(rows.find((r) => r.group === 'language')?.differs).toBe(false);
  });

  it('builds the PUT only from ticked groups and never clears with a null', () => {
    const c = cand({}, { subtitle: null });
    expect(requestFor(c, { description: true, publisher: false, subtitle: true })).toEqual({
      description: 'Spice.',
    });
    expect(requestFor(c, { publishedDate: true, isbn: true })).toEqual({
      publishedDate: '1990-09-01',
      isbn13: '9780441172719',
    });
  });

  it('previews covers only for https URLs', () => {
    expect(isPreviewableCover('https://covers.example/x.jpg')).toBe(true);
    expect(isPreviewableCover('http://covers.example/x.jpg')).toBe(false);
    expect(isPreviewableCover('javascript:alert(1)')).toBe(false);
    expect(isPreviewableCover(null)).toBe(false);
  });
});

describe('FetchDialog', () => {
  const candidates = vi.fn();
  const update = vi.fn();
  const fetchProviderCover = vi.fn();

  function setup(
    book = makeBook(),
    response = RESPONSE([cand(), cand({ externalId: 'OL2W', matchScore: 61, coverUrl: null })]),
  ) {
    TestBed.resetTestingModule();
    candidates.mockReset().mockReturnValue(of(response));
    update.mockReset().mockImplementation((_id, req) => of({ ...book, sent: req }));
    fetchProviderCover
      .mockReset()
      .mockReturnValue(of({ bookId: 7, coverUpdatedAt: '2026-11-01T00:00:00Z' }));
    TestBed.configureTestingModule({
      providers: [
        { provide: MetadataService, useValue: { candidates, update, fetchProviderCover } },
      ],
    });
    const fixture = TestBed.createComponent(FetchDialog);
    fixture.componentRef.setInput('book', book);
    const applied: unknown[] = [];
    const covers: unknown[] = [];
    fixture.componentInstance.applied.subscribe((a) => applied.push(a));
    fixture.componentInstance.coverApplied.subscribe((c) => covers.push(c));
    document.body.appendChild(fixture.nativeElement);
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    const q = <T extends HTMLElement>(id: string) =>
      el.querySelector<T>(`[data-testid="${id}"]`) as T;
    const settle = async () => {
      fixture.detectChanges();
      await fixture.whenStable();
      fixture.detectChanges();
    };
    const key = (target: HTMLElement, k: string, shiftKey = false) => {
      target.dispatchEvent(
        new KeyboardEvent('keydown', { key: k, shiftKey, bubbles: true, cancelable: true }),
      );
      fixture.detectChanges();
    };
    return { fixture, el, q, settle, key, applied, covers };
  }

  beforeEach(() => {
    document.body.innerHTML = '';
  });

  async function opened(t = setup()) {
    t.q('fetch-open').click();
    await t.settle();
    return t;
  }

  it('opens a labelled modal, searches with the book defaults and shows provider chips and scores', async () => {
    const t = await opened();
    const dialog = t.q('fetch-dialog');
    expect(dialog.getAttribute('role')).toBe('dialog');
    expect(dialog.getAttribute('aria-modal')).toBe('true');
    expect(dialog.getAttribute('aria-labelledby')).toBe('fetch-title');
    expect(candidates).toHaveBeenCalledWith(7, {});
    expect(t.q('provider-openlibrary').textContent).toContain('Open Library: found matches');
    expect(t.q('provider-googlebooks').textContent).toContain('Google Books: unavailable');
    expect(t.q('candidate-0').textContent).toContain('Match 88%');
    expect(t.q('candidate-1').textContent).toContain('Match 61%');
    expect(t.q<HTMLInputElement>('query-title').value).toBe('Dune');
    expect(t.q('fetch-live').textContent).toContain('2 candidates found');
  });

  it('selects the best candidate and applies the per-field defaults', async () => {
    const t = await opened();
    expect(t.q('candidate-0').getAttribute('aria-selected')).toBe('true');
    expect(t.q<HTMLInputElement>('tick-description').checked).toBe(true);
    expect(t.q<HTMLInputElement>('tick-publisher').checked).toBe(false);
    expect(t.q('tick-title')).toBeNull();
    expect(t.q<HTMLInputElement>('tick-cover').checked).toBe(true); // book has no cover
  });

  it('leaves the cover unticked when the book already has one', async () => {
    const t = await opened(setup(makeBook({}, { cover: 'EMBEDDED' })));
    expect(t.q<HTMLInputElement>('tick-cover').checked).toBe(false);
  });

  it('only re-sends an override when the query was edited', async () => {
    const t = await opened();
    t.q('query-search').click();
    await t.settle();
    expect(candidates).toHaveBeenLastCalledWith(7, {});
    const title = t.q<HTMLInputElement>('query-title');
    title.value = 'Dune Messiah';
    title.dispatchEvent(new Event('input'));
    t.q('query-search').click();
    await t.settle();
    expect(candidates).toHaveBeenLastCalledWith(7, {
      title: 'Dune Messiah',
      author: 'Frank Herbert',
    });
  });

  it('shows https allowlisted previews and a placeholder otherwise', async () => {
    const t = await opened();
    expect(t.q<HTMLImageElement>('cover-preview').src).toContain('https://covers.openlibrary.org');
    const insecure = setup(makeBook(), RESPONSE([cand({ coverUrl: 'http://x.test/c.jpg' })]));
    await opened(insecure);
    expect(insecure.q('cover-preview')).toBeNull();
    expect(insecure.q('cover-placeholder')).not.toBeNull();
  });

  it('applies PUT source for the ticked fields, then the provider cover, then closes', async () => {
    const t = await opened();
    t.q('tick-publisher').click();
    t.fixture.detectChanges();
    t.q('fetch-apply').click();
    await t.settle();
    expect(update).toHaveBeenCalledTimes(1);
    const [id, request] = update.mock.calls[0];
    expect(id).toBe(7);
    expect(request.source).toEqual({ provider: 'openlibrary', externalId: 'OL1W' });
    expect(request.publisher).toBe('Ace Books');
    expect(request.description).toBe('Spice.');
    expect(request.title).toBeUndefined();
    expect(fetchProviderCover).toHaveBeenCalledWith(7, {
      provider: 'openlibrary',
      externalId: 'OL1W',
    });
    expect(update.mock.invocationCallOrder[0]).toBeLessThan(
      fetchProviderCover.mock.invocationCallOrder[0],
    );
    expect(t.applied).toHaveLength(1);
    expect(t.covers).toHaveLength(1);
    expect(t.q('fetch-dialog')).toBeNull();
  });

  it('skips the cover request when the cover is unticked', async () => {
    const t = await opened();
    t.q('tick-cover').click();
    t.fixture.detectChanges();
    t.q('fetch-apply').click();
    await t.settle();
    expect(update).toHaveBeenCalled();
    expect(fetchProviderCover).not.toHaveBeenCalled();
  });

  it('does not fetch the cover when the PUT fails, and shows the error', async () => {
    const t = await opened();
    update.mockReturnValue(throwError(() => new ApiError('PROVIDER_NOT_FOUND', 'x', 404, null)));
    t.q('fetch-apply').click();
    await t.settle();
    expect(fetchProviderCover).not.toHaveBeenCalled();
    expect(t.q('fetch-error').textContent).toContain('provider is not available');
    expect(t.q('fetch-dialog')).not.toBeNull();
  });

  it('keeps the dialog open with a partial-success message when only the cover fails', async () => {
    const t = await opened();
    fetchProviderCover.mockReturnValue(
      throwError(() => new ApiError('COVER_FETCH_FAILED', 'x', 502, null)),
    );
    t.q('fetch-apply').click();
    await t.settle();
    expect(t.applied).toHaveLength(1);
    expect(t.q('fetch-error').textContent).toContain('fields were saved');
    expect(t.q('fetch-dialog')).not.toBeNull();
  });

  it('disables Apply with nothing ticked', async () => {
    const t = await opened();
    for (const id of [
      'tick-description',
      'tick-pageCount',
      'tick-isbn',
      'tick-categories',
      'tick-publishedDate',
      'tick-cover',
    ]) {
      const box = t.q<HTMLInputElement>(id);
      if (box?.checked) box.click();
    }
    t.fixture.detectChanges();
    expect(t.q<HTMLButtonElement>('fetch-apply').disabled).toBe(true);
  });

  it('shows the error from a failed search and an empty state', async () => {
    const t = setup(makeBook(), RESPONSE([]));
    await opened(t);
    expect(t.q('no-candidates')).not.toBeNull();
    candidates.mockReturnValue(throwError(() => new ApiError('VALIDATION_FAILED', 'x', 400, null)));
    t.q('query-search').click();
    await t.settle();
    expect(t.q('fetch-error').textContent).toContain('Enter an ISBN');
  });

  describe('keyboard', () => {
    it('moves the selection with arrow keys, Home and End, keeping roving tabindex', async () => {
      const t = await opened();
      const list = t.q('candidate-list');
      t.key(t.q('candidate-0'), 'ArrowDown');
      expect(t.q('candidate-1').getAttribute('aria-selected')).toBe('true');
      expect(t.q('candidate-1').getAttribute('tabindex')).toBe('0');
      expect(t.q('candidate-0').getAttribute('tabindex')).toBe('-1');
      await t.settle();
      expect(document.activeElement).toBe(t.q('candidate-1'));
      t.key(list, 'ArrowDown'); // clamped at the end
      expect(t.q('candidate-1').getAttribute('aria-selected')).toBe('true');
      t.key(list, 'Home');
      expect(t.q('candidate-0').getAttribute('aria-selected')).toBe('true');
      t.key(list, 'End');
      expect(t.q('candidate-1').getAttribute('aria-selected')).toBe('true');
      // New selection resets ticks: candidate 1 has no cover row.
      expect(t.q('tick-cover')).toBeNull();
    });

    it('toggles a tick with Space (native checkbox click) and keeps it keyboard reachable', async () => {
      const t = await opened();
      const box = t.q<HTMLInputElement>('tick-publisher');
      expect(box.tabIndex).toBe(0);
      box.click(); // what Space dispatches on a focused checkbox
      expect(box.checked).toBe(true);
    });

    it('closes on Escape and returns focus to the trigger', async () => {
      const t = await opened();
      t.key(t.q('fetch-dialog'), 'Escape');
      await t.settle();
      expect(t.q('fetch-dialog')).toBeNull();
      expect(document.activeElement).toBe(t.q('fetch-open'));
    });

    it('traps Tab inside the dialog, skipping roving tabindex=-1 options', async () => {
      const t = await opened();
      const dialog = t.q('fetch-dialog');
      const apply = t.q('fetch-apply');
      apply.focus();
      t.key(dialog, 'Tab');
      expect(document.activeElement).toBe(t.q('query-title'));
      t.key(dialog, 'Tab', true);
      expect(document.activeElement).toBe(apply);
    });
  });
});
