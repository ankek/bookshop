import { TestBed } from '@angular/core/testing';
import { ActivatedRoute, provideRouter } from '@angular/router';
import { of } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { Book, Page } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { BooksService } from '../../core/services/books.service';
import { CoverService } from '../../core/services/cover.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { MetadataService } from '../../core/services/metadata.service';
import { ProposalsService } from '../../core/services/proposals.service';
import { TasksService } from '../../core/services/tasks.service';
import { BookListPage } from './book-list.page';

const book = (id: number): Book =>
  ({
    id,
    libraryId: 1,
    metadata: { title: `Book ${id}`, authors: ['A'], seriesName: null, seriesNumber: null },
    files: [],
  }) as unknown as Book;

const PAGE = {
  content: [1, 2, 3, 4, 5].map(book),
  totalElements: 5,
  empty: false,
  number: 0,
  size: 40,
  totalPages: 1,
} as unknown as Page<Book>;

describe('BookListPage multi-select (FR-039)', () => {
  let caps: string[];
  const bulkEdit = vi.fn();

  async function setup() {
    TestBed.resetTestingModule();
    bulkEdit.mockReset().mockReturnValue(of({ updated: 2 }));
    TestBed.configureTestingModule({
      providers: [
        provideRouter([]),
        { provide: ActivatedRoute, useValue: { queryParams: of({}) } },
        { provide: AuthService, useValue: { can: (c: string) => caps.includes(c) } },
        {
          provide: BooksService,
          useValue: { watchList: () => of(PAGE), events: () => of() },
        },
        { provide: LibrariesService, useValue: { list: () => of([]) } },
        { provide: CoverService, useValue: { invalidate: () => undefined } },
        { provide: MetadataService, useValue: { bulkEdit } },
        { provide: ProposalsService, useValue: { startRefresh: () => of() } },
        { provide: TasksService, useValue: { poll: () => of() } },
      ],
    });
    const fixture = TestBed.createComponent(BookListPage);
    document.body.appendChild(fixture.nativeElement);
    fixture.componentRef.instance.layout.set('list');
    fixture.detectChanges();
    await fixture.whenStable();
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    const q = <T extends HTMLElement>(id: string) =>
      el.querySelector<T>(`[data-testid="${id}"]`) as T;
    const settle = async () => {
      fixture.detectChanges();
      await fixture.whenStable();
      fixture.detectChanges();
    };
    const box = (id: number) => q<HTMLInputElement>(`select-${id}`);
    const checked = () => [1, 2, 3, 4, 5].filter((id) => box(id).checked);
    const click = async (id: number, shiftKey = false) => {
      box(id).dispatchEvent(new MouseEvent('click', { bubbles: true, shiftKey }));
      await settle();
    };
    const key = async (target: HTMLElement | Document, k: string, init: KeyboardEventInit = {}) => {
      target.dispatchEvent(
        new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true, ...init }),
      );
      await settle();
    };
    return { fixture, el, q, box, checked, click, key, settle };
  }

  beforeEach(() => {
    caps = ['CAN_BULK_EDIT', 'CAN_BULK_METADATA_REFRESH'];
    document.body.innerHTML = '';
  });

  it('shows no checkboxes or hints without a bulk capability', async () => {
    caps = [];
    const t = await setup();
    expect(t.el.querySelector('[data-testid="select-1"]')).toBeNull();
    expect(t.el.querySelector('[data-testid="selection-hints"]')).toBeNull();
  });

  it('gives each row checkbox an accessible name and shows hints', async () => {
    const t = await setup();
    expect(t.box(1).getAttribute('aria-label')).toBe('Select Book 1');
    expect(t.q('selection-hints').textContent).toContain('Ctrl/Cmd+A');
    expect(t.el.querySelector('[data-testid="selection-bar"]')).toBeNull();
  });

  it('selecting shows the bar with the count and announces politely', async () => {
    const t = await setup();
    await t.click(2);
    expect(t.q('selection-count').textContent).toContain('1 selected');
    expect(t.q('selection-live').getAttribute('aria-live')).toBe('polite');
    expect(t.q('selection-live').textContent).toContain('1 books selected');
    expect(t.q('bulk-edit-open')).toBeTruthy();
    expect(t.q('selection-refresh')).toBeTruthy();
  });

  it('shift-click selects the range from the last toggled row', async () => {
    const t = await setup();
    await t.click(2);
    await t.click(4, true);
    expect(t.checked()).toEqual([2, 3, 4]);
    expect(t.q('selection-count').textContent).toContain('3 selected');
  });

  it('Space toggles the focused row', async () => {
    const t = await setup();
    const row = t.q('row-3');
    row.focus();
    await t.key(row, ' ');
    expect(t.checked()).toEqual([3]);
    await t.key(row, ' ');
    expect(t.checked()).toEqual([]);
  });

  it('ArrowDown moves focus to the next row', async () => {
    const t = await setup();
    const row = t.q('row-1');
    row.focus();
    await t.key(row, 'ArrowDown');
    expect(document.activeElement).toBe(t.q('row-2'));
  });

  it('Ctrl+A selects the page and Cmd+A too; Esc clears', async () => {
    const t = await setup();
    await t.key(document.body, 'a', { ctrlKey: true });
    expect(t.checked()).toEqual([1, 2, 3, 4, 5]);
    await t.key(document.body, 'Escape');
    expect(t.checked()).toEqual([]);
    await t.key(document.body, 'a', { metaKey: true });
    expect(t.checked()).toEqual([1, 2, 3, 4, 5]);
    expect(t.q('selection-live').textContent).toContain('5 books selected');
  });

  it('ignores the shortcuts while typing in an input', async () => {
    const t = await setup();
    const input = document.createElement('input');
    input.type = 'text';
    t.el.appendChild(input);
    await t.key(input, 'a', { ctrlKey: true });
    expect(t.checked()).toEqual([]);
    await t.click(1);
    await t.key(input, 'Escape');
    expect(t.checked()).toEqual([1]);
  });

  it('the header checkbox selects and clears the page', async () => {
    const t = await setup();
    t.q<HTMLInputElement>('select-page').click();
    await t.settle();
    expect(t.checked()).toEqual([1, 2, 3, 4, 5]);
    t.q<HTMLInputElement>('select-page').click();
    await t.settle();
    expect(t.checked()).toEqual([]);
  });

  it('Clear empties the selection and removes the bar', async () => {
    const t = await setup();
    await t.click(1);
    t.q('selection-clear').click();
    await t.settle();
    expect(t.checked()).toEqual([]);
    expect(t.el.querySelector('[data-testid="selection-bar"]')).toBeNull();
    expect(t.q('selection-live').textContent).toContain('Selection cleared');
  });

  it('hides Bulk edit without CAN_BULK_EDIT but keeps Refresh', async () => {
    caps = ['CAN_BULK_METADATA_REFRESH'];
    const t = await setup();
    await t.click(1);
    expect(t.el.querySelector('[data-testid="bulk-edit-open"]')).toBeNull();
    expect(t.q('selection-refresh')).toBeTruthy();
  });

  it('Bulk edit opens the dialog for the selected ids; success clears and announces', async () => {
    const t = await setup();
    await t.click(1);
    await t.click(3);
    t.q('bulk-edit-open').click();
    await t.settle();
    expect(t.q('bulk-title').textContent).toContain('Edit 2 books');
    const publisher = t.q<HTMLInputElement>('bulk-value-publisher');
    publisher.value = 'Tor';
    publisher.dispatchEvent(new Event('input', { bubbles: true }));
    await t.settle();
    t.q('bulk-review').click();
    await t.settle();
    t.q('bulk-confirm').click();
    await t.settle();
    expect(bulkEdit).toHaveBeenCalledWith({ bookIds: [1, 3], set: { publisher: 'Tor' } });
    expect(t.checked()).toEqual([]);
    expect(t.q('selection-live').textContent).toContain('Updated 2 books.');
  });

  it('Refresh metadata opens the refresh dialog scoped to the selection', async () => {
    const t = await setup();
    await t.click(2);
    await t.click(5);
    t.q('selection-refresh').click();
    await t.settle();
    expect(t.q('refresh-scope').textContent).toContain('2');
  });

  it('Esc in an open dialog closes the dialog and keeps the selection', async () => {
    const t = await setup();
    await t.click(1);
    t.q('bulk-edit-open').click();
    await t.settle();
    await t.key(t.q('bulk-dialog'), 'Escape');
    expect(t.el.querySelector('[data-testid="bulk-dialog"]')).toBeNull();
    expect(t.checked()).toEqual([1]);
  });
});
