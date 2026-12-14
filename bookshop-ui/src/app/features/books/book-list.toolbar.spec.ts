import { TestBed } from '@angular/core/testing';
import { ActivatedRoute, provideRouter } from '@angular/router';
import { of } from 'rxjs';
import { describe, expect, it } from 'vitest';

import { Book, Page } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { BooksService } from '../../core/services/books.service';
import { CoverService } from '../../core/services/cover.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { MetadataService } from '../../core/services/metadata.service';
import { ProposalsService } from '../../core/services/proposals.service';
import { TasksService } from '../../core/services/tasks.service';
import { BookListPage } from './book-list.page';

const book = (id: number, readStatus: string): Book =>
  ({
    id,
    libraryId: 1,
    metadata: { title: `Book ${id}`, authors: ['A'], seriesName: null, seriesNumber: null },
    files: [],
    readStatus,
    hiddenCopyCount: 0,
  }) as unknown as Book;

const PAGE = {
  content: [book(1, 'UNREAD'), book(2, 'READING'), book(3, 'READ')],
  totalElements: 3,
  empty: false,
  number: 0,
  size: 40,
  totalPages: 1,
} as unknown as Page<Book>;

async function setup(params: Record<string, unknown>) {
  TestBed.resetTestingModule();
  TestBed.configureTestingModule({
    providers: [
      provideRouter([]),
      { provide: ActivatedRoute, useValue: { queryParams: of(params) } },
      { provide: AuthService, useValue: { can: () => true } },
      { provide: BooksService, useValue: { watchList: () => of(PAGE), events: () => of() } },
      { provide: LibrariesService, useValue: { list: () => of([]) } },
      {
        provide: CoverService,
        useValue: { invalidate: () => undefined, invalidated$: of(), cover: () => of(null) },
      },
      { provide: MetadataService, useValue: { bulkEdit: () => of({ updated: 0 }) } },
      { provide: ProposalsService, useValue: { startRefresh: () => of() } },
      { provide: TasksService, useValue: { poll: () => of() } },
    ],
  });
  const fixture = TestBed.createComponent(BookListPage);
  document.body.appendChild(fixture.nativeElement);
  fixture.detectChanges();
  await fixture.whenStable();
  fixture.detectChanges();
  return fixture.nativeElement as HTMLElement;
}

describe('BookListPage toolbar and cards', () => {
  it('shows a status badge with text only for Reading and Read', async () => {
    const el = await setup({});
    const badges = [...el.querySelectorAll('[data-testid="status-badge"]')].map((b) =>
      b.textContent?.replace(/\s+/g, ' ').trim(),
    );
    expect(badges).toEqual(['◐ Reading', '✓ Read']);
  });

  it('lists active filters as removable chips with one Clear filters button', async () => {
    const el = await setup({ format: 'EPUB', readStatus: ['READING'], matchScoreMax: '59' });
    const group = el.querySelector('.active') as HTMLElement;
    const labels = [...group.querySelectorAll('.removable')].map((b) =>
      b.getAttribute('aria-label'),
    );
    expect(labels).toEqual([
      'Remove filter: Format: EPUB',
      'Remove filter: Status: Reading',
      'Remove filter: Low confidence < 60',
    ]);
    expect(group.textContent).toContain('Clear filters');
  });

  it('has no active-filter row without filters, and keeps the shortcuts disclosure', async () => {
    const el = await setup({});
    expect(el.querySelector('.active')).toBeNull();
    const hints = el.querySelector('details[data-testid="selection-hints"]') as HTMLElement;
    expect(hints.querySelector('summary')?.textContent).toContain('Keyboard shortcuts');
    expect(hints.textContent).toContain('Ctrl/Cmd+A');
  });
});
