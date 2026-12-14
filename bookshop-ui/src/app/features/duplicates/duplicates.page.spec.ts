import { TestBed } from '@angular/core/testing';
import { ActivatedRoute, convertToParamMap } from '@angular/router';
import { NEVER, of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../../core/api/api';
import type {
  DuplicateGroup,
  DuplicateMember,
  DuplicatePage,
} from '../../core/api/duplicates.types';
import { DuplicatesService } from '../../core/services/duplicates.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { DuplicatesPage } from './duplicates.page';

function member(id: number, over: Partial<DuplicateMember> = {}): DuplicateMember {
  return {
    bookId: id,
    title: `Book ${id}`,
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

function group(id: string, a: number, b: number, confidence: 'HIGH' | 'LOW' = 'HIGH', extra = 0) {
  const members = [member(a), member(b)];
  for (let i = 1; i <= extra; i++) members.push(member(b + i));
  return {
    id,
    confidence,
    suggestedKeeperId: a,
    keeperId: null,
    keeperDeleted: false,
    members,
    hiddenCount: 0,
  } satisfies DuplicateGroup;
}

function pageOf(items: DuplicateGroup[], total = items.length): DuplicatePage {
  return { items, page: 0, size: 25, total };
}

describe('DuplicatesPage', () => {
  const list = vi.fn();
  const hide = vi.fn();
  const unhide = vi.fn();
  const dismiss = vi.fn();
  const undismiss = vi.fn();

  async function setup(items: DuplicateGroup[] = [group('g1', 1, 2), group('g2', 3, 4, 'LOW')]) {
    TestBed.resetTestingModule();
    list.mockReset().mockImplementation(() => of(pageOf(items)));
    hide.mockReset().mockReturnValue(of({ hidden: 2, unchanged: 0, groups: 2, hiddenIds: [] }));
    unhide.mockReset().mockReturnValue(of({ hidden: 1, unchanged: 0, groups: 1, hiddenIds: [] }));
    dismiss.mockReset().mockReturnValue(of({ pairs: 1 }));
    undismiss.mockReset().mockReturnValue(of({ pairs: 1 }));
    TestBed.configureTestingModule({
      providers: [
        {
          provide: ActivatedRoute,
          useValue: { snapshot: { paramMap: convertToParamMap({ id: '7' }) } },
        },
        {
          provide: DuplicatesService,
          useValue: {
            list,
            hide,
            unhide,
            dismiss,
            undismiss,
            setKeeper: vi.fn(),
            changes: () => NEVER,
          },
        },
        {
          provide: LibrariesService,
          useValue: {
            health: () =>
              of({ duplicates: { candidateGroups: 2, candidateBooks: 4, hiddenBooks: 5 } }),
          },
        },
      ],
    });
    const fixture = TestBed.createComponent(DuplicatesPage);
    document.body.appendChild(fixture.nativeElement);
    const el = fixture.nativeElement as HTMLElement;
    const settle = async () => {
      fixture.detectChanges();
      await fixture.whenStable();
      fixture.detectChanges();
    };
    await settle();
    const q = <T extends HTMLElement>(id: string) => el.querySelector<T>(`[data-testid="${id}"]`);
    return { fixture, el, q, settle };
  }

  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('loads candidates for the route library and pre-selects nothing', async () => {
    const { q, el } = await setup();
    expect(list).toHaveBeenCalledWith(7, {
      view: 'candidates',
      confidence: 'all',
      page: 0,
      size: 25,
    });
    expect(el.querySelectorAll('article').length).toBe(2);
    expect(el.querySelectorAll('input[type=checkbox]:checked').length).toBe(0);
    expect(q('bulk-bar')).toBeNull();
    expect(q('tab-candidates')!.textContent).toContain('Candidates (2)');
    expect(q('tab-hidden')!.textContent).toContain('Hidden (5)');
    expect(q('live')!.textContent).toContain('2 groups shown');
  });

  it('"Select all high-confidence" selects HIGH groups only, never LOW', async () => {
    const { q, settle } = await setup();
    q('select-high')!.click();
    await settle();
    expect(q<HTMLInputElement>('group-select-g1')!.checked).toBe(true);
    expect(q<HTMLInputElement>('group-select-g2')!.checked).toBe(false);
    expect(q('bulk-count')!.textContent).toContain('1 group selected');
  });

  it('bulk hide: confirm names the book count, then sends keeper plus the other members', async () => {
    const { q, settle, el } = await setup([group('g1', 1, 2, 'HIGH', 1), group('g2', 4, 5)]);
    q('select-high')!.click();
    await settle();
    q<HTMLInputElement>('keeper-2')!.click(); // change keeper of g1 to book 2
    await settle();
    q('bulk-hide')!.focus();
    q('bulk-hide')!.click();
    await settle();
    expect(q('confirm-dialog')!.getAttribute('role')).toBe('dialog');
    expect(q('confirm-dialog')!.getAttribute('aria-modal')).toBe('true');
    // g1: keeper 2, hides 1 and 3 (2 books); g2: keeper 4, hides 5 (1 book) => 3 books in 2 groups
    expect(q('confirm-title')!.textContent).toContain('Hide 3 books in 2 groups?');
    expect(el.querySelector('[data-testid="confirm-dialog"] input[type=text]')).toBeNull();
    q('confirm-submit')!.click();
    await settle();
    expect(hide).toHaveBeenCalledWith(7, {
      groups: [
        { keeperId: 2, bookIds: [1, 3] },
        { keeperId: 4, bookIds: [5] },
      ],
    });
    expect(q('confirm-dialog')).toBeNull();
    expect(q('bulk-bar')).toBeNull();
  });

  it('confirm dialog: focus moves in, Tab is trapped, Escape cancels and returns focus', async () => {
    const { q, settle } = await setup();
    q('select-high')!.click();
    await settle();
    const trigger = q<HTMLButtonElement>('bulk-hide')!;
    trigger.focus();
    trigger.click();
    await settle();
    const cancel = q<HTMLButtonElement>('confirm-cancel')!;
    const submit = q<HTMLButtonElement>('confirm-submit')!;
    expect(document.activeElement).toBe(cancel);
    submit.focus();
    submit.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true }),
    );
    expect(document.activeElement).toBe(cancel);
    cancel.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Tab', shiftKey: true, bubbles: true, cancelable: true }),
    );
    expect(document.activeElement).toBe(submit);
    q('confirm-dialog')!.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }),
    );
    await settle();
    expect(q('confirm-dialog')).toBeNull();
    expect(hide).not.toHaveBeenCalled();
    expect(document.activeElement).toBe(q('bulk-hide'));
  });

  it('per-group hide uses the suggested keeper without a dialog', async () => {
    const { q, settle } = await setup();
    q('group-hide-g1')!.click();
    await settle();
    expect(hide).toHaveBeenCalledWith(7, { groups: [{ keeperId: 1, bookIds: [2] }] });
  });

  it('"Not duplicates" dismisses the group members', async () => {
    const { q, settle } = await setup();
    q('group-dismiss-g1')!.click();
    await settle();
    expect(dismiss).toHaveBeenCalledWith(7, [1, 2]);
  });

  it('switches tabs with the arrow keys and requests the hidden view', async () => {
    const { q, settle } = await setup();
    expect(q('tab-candidates')!.getAttribute('aria-selected')).toBe('true');
    q('tab-candidates')!.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true, cancelable: true }),
    );
    await settle();
    expect(q('tab-hidden')!.getAttribute('aria-selected')).toBe('true');
    expect(document.activeElement).toBe(q('tab-hidden'));
    expect(list).toHaveBeenLastCalledWith(7, {
      view: 'hidden',
      confidence: undefined,
      page: 0,
      size: 25,
    });
  });

  it('hidden tab: bulk unhide sends the hidden members of the selected groups', async () => {
    const hiddenGroup: DuplicateGroup = {
      ...group('h1', 1, 2),
      keeperId: 1,
      members: [member(1), member(2, { hidden: true }), member(3, { hidden: true })],
    };
    const { q, settle } = await setup([hiddenGroup]);
    q('tab-hidden')!.click();
    await settle();
    q<HTMLInputElement>('group-select-h1')!.click();
    await settle();
    q('bulk-unhide')!.click();
    await settle();
    expect(unhide).toHaveBeenCalledWith(7, [2, 3]);
  });

  it('dismissed tab: Undo restores the group', async () => {
    const { q, settle } = await setup();
    q('tab-dismissed')!.click();
    await settle();
    q('group-undismiss-g1')!.click();
    await settle();
    expect(undismiss).toHaveBeenCalledWith(7, [1, 2]);
  });

  it('filters by confidence and resets to page 0', async () => {
    const { q, settle } = await setup();
    q('confidence-high')!.click();
    await settle();
    expect(list).toHaveBeenLastCalledWith(7, {
      view: 'candidates',
      confidence: 'high',
      page: 0,
      size: 25,
    });
  });

  it('paginates zero-based', async () => {
    const { q, settle } = await setup();
    list.mockImplementation(() => of(pageOf([group('g1', 1, 2)], 60)));
    q('confidence-low')!.click();
    await settle();
    expect(q('page-label')!.textContent).toContain('1 / 3');
    q('page-next')!.click();
    await settle();
    expect(list).toHaveBeenLastCalledWith(7, expect.objectContaining({ page: 1 }));
  });

  it('shows the empty state', async () => {
    const { q } = await setup([]);
    expect(q('empty')!.textContent).toContain('No duplicates to review.');
  });

  it('shows a retryable error state', async () => {
    const { q, settle } = await setup();
    list.mockImplementation(() => throwError(() => new ApiError('INTERNAL_ERROR', 'boom', 500)));
    q('tab-hidden')!.click();
    await settle();
    expect(q('load-error')).not.toBeNull();
    list.mockImplementation(() => of(pageOf([group('g1', 1, 2)])));
    q('load-error')!.querySelector('button')!.click();
    await settle();
    expect(q('load-error')).toBeNull();
  });

  it('shows the forbidden state when the API answers FORBIDDEN', async () => {
    TestBed.resetTestingModule();
    list
      .mockReset()
      .mockImplementation(() => throwError(() => new ApiError('FORBIDDEN', 'no', 403)));
    TestBed.configureTestingModule({
      providers: [
        {
          provide: ActivatedRoute,
          useValue: { snapshot: { paramMap: convertToParamMap({ id: '7' }) } },
        },
        { provide: DuplicatesService, useValue: { list, changes: () => NEVER } },
        { provide: LibrariesService, useValue: { health: () => NEVER } },
      ],
    });
    const fixture = TestBed.createComponent(DuplicatesPage);
    fixture.detectChanges();
    await fixture.whenStable();
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    expect(el.querySelector('[data-testid="forbidden"]')!.textContent).toContain('permission');
    expect(el.querySelector('[role="tablist"]')).toBeNull();
  });

  it('shows an action error when hide is rejected', async () => {
    const { q, settle } = await setup();
    hide.mockReturnValue(throwError(() => new ApiError('VALIDATION_FAILED', 'x', 400)));
    q('group-hide-g1')!.click();
    await settle();
    expect(q('action-error')).not.toBeNull();
  });
});
