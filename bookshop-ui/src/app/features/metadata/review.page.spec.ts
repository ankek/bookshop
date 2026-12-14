import { TestBed } from '@angular/core/testing';
import { ActivatedRoute, convertToParamMap, provideRouter } from '@angular/router';
import { BehaviorSubject, Subject, of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../../core/api/api';
import { Proposal } from '../../core/api/metadata.types';
import { Task } from '../../core/api/types';
import { LibrariesService } from '../../core/services/libraries.service';
import { ProposalsService } from '../../core/services/proposals.service';
import { TasksService } from '../../core/services/tasks.service';
import { actionForKey } from './review-shortcuts';
import { ReviewPage } from './review.page';

const proposal = (id: string, score: number, over: Partial<Proposal> = {}): Proposal => ({
  id,
  bookId: Number(id.replace(/\D/g, '')) || 1,
  title: `Book ${id}`,
  taskId: 'task-1',
  provider: 'openlibrary',
  externalId: 'x',
  matchScore: score,
  createdAt: '2026-11-01T00:00:00Z',
  expiresAt: '2026-12-01T00:00:00Z',
  coverUrl: null,
  fields: [
    { field: 'title', current: 'Old', proposed: 'New', currentSource: 'EMBEDDED' },
    { field: 'authors', current: [], proposed: ['A. Writer'], currentSource: null },
  ],
  ...over,
});

const page = (content: Proposal[]) => ({
  content,
  totalElements: content.length,
  totalPages: 1,
  number: 0,
  size: 20,
  first: true,
  last: true,
});

describe('ReviewPage', () => {
  const list = vi.fn();
  const apply = vi.fn();
  const applyAll = vi.fn();
  const reject = vi.fn();
  let events: Subject<Task>;
  let params: BehaviorSubject<ReturnType<typeof convertToParamMap>>;

  function setup(rows = [proposal('p1', 95), proposal('p2', 80), proposal('p3', 60)]) {
    TestBed.resetTestingModule();
    list.mockReset().mockReturnValue(of(page(rows)));
    apply.mockReset().mockReturnValue(of({ results: [], remaining: 0 }));
    applyAll.mockReset().mockReturnValue(of({ results: [], remaining: 0 }));
    reject.mockReset().mockReturnValue(of({ rejected: 1 }));
    events = new Subject<Task>();
    params = new BehaviorSubject(convertToParamMap({}));
    TestBed.configureTestingModule({
      providers: [
        provideRouter([]),
        { provide: ProposalsService, useValue: { list, apply, applyAll, reject } },
        { provide: LibrariesService, useValue: { list: () => of([{ id: 3, name: 'Main' }]) } },
        { provide: TasksService, useValue: { events: () => events } },
        { provide: ActivatedRoute, useValue: { queryParamMap: params } },
      ],
    });
    const fixture = TestBed.createComponent(ReviewPage);
    document.body.appendChild(fixture.nativeElement);
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    const q = <T extends HTMLElement>(id: string, root: ParentNode = el) =>
      root.querySelector<T>(`[data-testid="${id}"]`) as T;
    const row = (id: string) => q(`row-${id}`);
    const settle = async () => {
      fixture.detectChanges();
      await fixture.whenStable();
      fixture.detectChanges();
    };
    const key = async (k: string, target: EventTarget = document.body) => {
      target.dispatchEvent(
        new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true }),
      );
      await settle();
    };
    return { fixture, el, q, row, settle, key };
  }

  beforeEach(() => document.body.replaceChildren());

  it('loads sorted by score with the default query', () => {
    setup();
    expect(list).toHaveBeenCalledWith(
      expect.objectContaining({ sort: 'matchScore', direction: 'desc', page: 0 }),
    );
  });

  it('uses the taskId query param as the run filter', () => {
    const { q, fixture } = setup();
    params.next(convertToParamMap({ taskId: 'abc12345-xyz' }));
    expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ taskId: 'abc12345-xyz' }));
    fixture.detectChanges();
    expect(q('filter-run')).toBeTruthy();
  });

  it('filters by library and score range', async () => {
    const { q, settle } = setup();
    const lib = q<HTMLSelectElement>('filter-library');
    lib.value = '3';
    lib.dispatchEvent(new Event('change'));
    const min = q<HTMLInputElement>('filter-min');
    min.value = '70';
    min.dispatchEvent(new Event('input'));
    const max = q<HTMLInputElement>('filter-max');
    max.value = '99';
    max.dispatchEvent(new Event('input'));
    q('filter-apply').click();
    await settle();
    expect(list).toHaveBeenLastCalledWith(
      expect.objectContaining({ libraryId: 3, minScore: 70, maxScore: 99 }),
    );
  });

  it('refetches when a refresh task reaches a terminal state', () => {
    setup();
    list.mockClear();
    events.next({ id: 't', type: 'METADATA_REFRESH', status: 'RUNNING' } as Task);
    expect(list).not.toHaveBeenCalled();
    events.next({ id: 't', type: 'METADATA_REFRESH', status: 'COMPLETED' } as Task);
    expect(list).toHaveBeenCalledTimes(1);
  });

  it('j/k move the focused row and focus it', async () => {
    const { row, key, fixture } = setup();
    await key('j');
    expect(row('p2').getAttribute('aria-current')).toBe('true');
    expect(document.activeElement).toBe(row('p2'));
    await key('j');
    await key('j');
    expect(row('p3').getAttribute('aria-current')).toBe('true');
    await key('k');
    expect(row('p2').getAttribute('aria-current')).toBe('true');
    expect(fixture.nativeElement).toBeTruthy();
  });

  it('a approves the focused book with all fields', async () => {
    const { key } = setup();
    await key('a');
    expect(apply).toHaveBeenCalledWith({ items: [{ id: 'p1' }] });
  });

  it('a sends only the ticked fields when some are unticked', async () => {
    const { key, q, row } = setup();
    await key(' ');
    q<HTMLInputElement>('field-check-authors', row('p1')).click();
    await key('a');
    expect(apply).toHaveBeenCalledWith({ items: [{ id: 'p1', fields: ['title'] }] });
  });

  it('r rejects the focused book', async () => {
    const { key } = setup();
    await key('j');
    await key('r');
    expect(reject).toHaveBeenCalledWith({ ids: ['p2'] });
  });

  it('Space expands the diff and a field approve sends that field only', async () => {
    const { key, q, row, settle } = setup();
    expect(q('field-title', row('p1'))).toBeFalsy();
    await key(' ');
    expect(q('field-title', row('p1'))).toBeTruthy();
    q('field-approve-title', row('p1')).click();
    await settle();
    expect(apply).toHaveBeenCalledWith({ items: [{ id: 'p1', fields: ['title'] }] });
    await key(' ');
    expect(q('field-title', row('p1'))).toBeFalsy();
  });

  it('? toggles help and Escape closes it', async () => {
    const { key, q } = setup();
    await key('?');
    expect(q('review-help')).toBeTruthy();
    await key('Escape');
    expect(q('review-help')).toBeFalsy();
  });

  it('ignores shortcuts while typing in an input', async () => {
    const { key, q } = setup();
    await key('a', q('filter-min'));
    await key('j', q('filter-min'));
    expect(apply).not.toHaveBeenCalled();
    expect(actionForKey(new KeyboardEvent('keydown', { key: 'a', ctrlKey: true }))).toBeNull();
  });

  it('every shortcut has a visible hint and a button equivalent', () => {
    const { q, el } = setup();
    const hints = q('review-hints').textContent ?? '';
    for (const k of ['j', 'k', 'a', 'r', 'Space', '?']) expect(hints).toContain(k);
    expect(q('row-approve').textContent).toContain('(a)');
    expect(q('row-reject').textContent).toContain('(r)');
    expect(q('row-toggle').textContent).toContain('(Space)');
    expect(q('review-help-toggle')).toBeTruthy();
    expect(el.querySelectorAll('[data-testid="row-approve"]').length).toBe(3);
  });

  it('button clicks approve and reject a book', async () => {
    const { q, row, settle } = setup();
    q('row-approve', row('p2')).click();
    await settle();
    expect(apply).toHaveBeenCalledWith({ items: [{ id: 'p2' }] });
    q('row-reject', row('p3')).click();
    await settle();
    expect(reject).toHaveBeenCalledWith({ ids: ['p3'] });
  });

  it('shows skip reasons inline after apply and keeps the stale row', async () => {
    const { key, q, row, settle } = setup();
    apply.mockReturnValue(
      of({
        results: [
          {
            id: 'p1',
            bookId: 1,
            applied: [],
            skipped: [{ field: 'title', reason: 'LOCKED' }],
          },
        ],
        remaining: 0,
      }),
    );
    await key('a');
    await settle();
    expect(q('row-skips', row('p1')).textContent).toContain('title');
    expect(q('row-skips', row('p1')).textContent).toContain('locked');
    expect(q('review-live').textContent).toContain('Skipped');
  });

  it('approve-all asks for confirmation then calls applyAll with threshold and library', async () => {
    const { q, settle } = setup();
    const lib = q<HTMLSelectElement>('filter-library');
    lib.value = '3';
    lib.dispatchEvent(new Event('change'));
    const min = q<HTMLInputElement>('bulk-min');
    min.value = '85';
    min.dispatchEvent(new Event('input'));
    await settle();
    q('bulk-start').click();
    await settle();
    expect(applyAll).not.toHaveBeenCalled();
    expect(q('bulk-confirm').textContent).toContain('85');
    q('bulk-confirm-yes').click();
    await settle();
    expect(applyAll).toHaveBeenCalledWith(85, 3);
    expect(q('review-live').textContent).toContain('0 remaining');
  });

  it('approve-all can be cancelled and rejects an out-of-range threshold', async () => {
    const { q, settle } = setup();
    q('bulk-start').click();
    await settle();
    q('bulk-cancel').click();
    await settle();
    expect(applyAll).not.toHaveBeenCalled();
    const min = q<HTMLInputElement>('bulk-min');
    min.value = '150';
    min.dispatchEvent(new Event('input'));
    await settle();
    expect(q<HTMLButtonElement>('bulk-start').disabled).toBe(true);
  });

  it('PROPOSAL_NOT_FOUND shows a notice and refetches', async () => {
    const { key, q, settle } = setup();
    apply.mockReturnValue(
      throwError(() => new ApiError('PROPOSAL_NOT_FOUND' as never, 'gone', 404)),
    );
    list.mockClear();
    await key('a');
    await settle();
    expect(q('review-notice').textContent).toContain('expired');
    expect(list).toHaveBeenCalledTimes(1);
  });

  it('keeps focus in range after the focused row disappears', async () => {
    const { key, row, fixture, settle } = setup();
    await key('j');
    await key('j');
    list.mockReturnValue(of(page([proposal('p1', 95), proposal('p2', 80)])));
    await key('r');
    await settle();
    expect(row('p2').getAttribute('aria-current')).toBe('true');
    expect(document.activeElement).toBe(row('p2'));
    expect(fixture.componentInstance.focus()).toBe(1);
  });

  it('shows the empty state', () => {
    const { q } = setup([]);
    expect(q('review-empty')).toBeTruthy();
  });
});
