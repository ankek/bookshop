import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { Subject, of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../../core/api/api';
import { METADATA_GROUPS, lockKey } from '../../core/api/metadata.types';
import { Book } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { BookEvent, BooksService } from '../../core/services/books.service';
import { MetadataService, toMetadataError } from '../../core/services/metadata.service';
import { BookDetailPage } from '../books/book-detail.page';
import { MetadataEdit } from './metadata-edit.component';

function makeBook(overrides: Record<string, unknown> = {}): Book {
  const locks = Object.fromEntries(METADATA_GROUPS.map((g) => [lockKey(g), false]));
  const sources = Object.fromEntries(METADATA_GROUPS.map((g) => [g, null]));
  return {
    id: 7,
    libraryId: 1,
    metadata: {
      title: 'Dune',
      subtitle: null,
      authors: ['Frank Herbert'],
      description: null,
      publisher: 'Chilton',
      publishedDate: '1965',
      seriesName: null,
      seriesNumber: null,
      seriesTotal: null,
      isbn10: null,
      isbn13: null,
      pageCount: 412,
      language: 'en',
      categories: [],
      tags: [],
      coverUpdatedAt: null,
      ...locks,
      allLocked: false,
      fieldSources: { ...sources, title: 'EMBEDDED', publisher: 'PROVIDER:openlibrary' },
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

function validation(details: string[]): ApiError {
  return toMetadataError(
    new ApiError('VALIDATION_FAILED', 'Validation failed', 400, details),
  ) as ApiError;
}

describe('MetadataEdit', () => {
  const update = vi.fn();

  function setup(book = makeBook()) {
    TestBed.resetTestingModule();
    update.mockReset();
    TestBed.configureTestingModule({
      providers: [{ provide: MetadataService, useValue: { update } }],
    });
    const fixture = TestBed.createComponent(MetadataEdit);
    fixture.componentRef.setInput('book', book);
    const saved: Book[] = [];
    let closed = 0;
    fixture.componentInstance.saved.subscribe((b) => saved.push(b));
    fixture.componentInstance.closed.subscribe(() => closed++);
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    const input = (key: string) => el.querySelector<HTMLInputElement>(`#me-${key}`)!;
    const type = (key: string, value: string) => {
      const node = input(key);
      node.value = value;
      node.dispatchEvent(new Event('input'));
      fixture.detectChanges();
    };
    const byTestId = (id: string) => el.querySelector<HTMLButtonElement>(`[data-testid="${id}"]`)!;
    const key = (target: Element, name: string, init: KeyboardEventInit = {}) => {
      target.dispatchEvent(new KeyboardEvent('keydown', { key: name, bubbles: true, ...init }));
      fixture.detectChanges();
    };
    return { fixture, el, input, type, byTestId, key, saved, closed: () => closed };
  }

  it('renders grouped sections with labelled inputs, lock toggles and provenance badges', () => {
    const { el, input } = setup();
    const headings = [...el.querySelectorAll('h3')].map((h) => h.textContent?.trim());
    expect(headings).toEqual(['Identity', 'Publication', 'Content', 'Series']);
    expect(input('title').value).toBe('Dune');
    expect(el.querySelector('label[for="me-title"]')?.textContent).toContain('Title');
    expect(el.querySelector('[aria-label="Lock Title"]')?.getAttribute('aria-pressed')).toBe(
      'false',
    );
    expect(el.querySelector('[data-group="isbn"] app-lock-toggle')).not.toBeNull();
    expect(el.querySelector('[data-group="title"] app-provenance-badge')?.textContent).toContain(
      'From file',
    );
    expect(
      el.querySelector('[data-group="publisher"] app-provenance-badge')?.textContent,
    ).toContain('From Open Library');
    expect((el.querySelector('[data-testid="edit-save"]') as HTMLButtonElement).disabled).toBe(
      true,
    );
  });

  it('sends a minimal partial PUT with only changed keys and lock changes', () => {
    const t = setup();
    const result = makeBook({ title: 'Dune Messiah' });
    update.mockReturnValue(of(result));
    t.type('title', '  Dune Messiah ');
    t.type('tags', 'classic\n\n sci-fi ');
    t.fixture.nativeElement.querySelector('[aria-label="Lock Language"]').click();
    t.fixture.detectChanges();

    expect(t.byTestId('edit-save').disabled).toBe(false);
    t.byTestId('edit-save').click();

    expect(update).toHaveBeenCalledTimes(1);
    expect(update).toHaveBeenCalledWith(7, {
      title: 'Dune Messiah',
      tags: ['classic', 'sci-fi'],
      languageLocked: true,
    });
    expect(t.saved).toEqual([result]);
  });

  it('clears fields with null and clears the whole series with its name', () => {
    const t = setup(
      makeBook({ subtitle: 'Book one', seriesName: 'Dune', seriesNumber: 1, seriesTotal: 6 }),
    );
    update.mockReturnValue(of(makeBook()));
    t.type('subtitle', '');
    t.type('seriesName', '');
    t.byTestId('edit-save').click();
    expect(update).toHaveBeenCalledWith(7, {
      subtitle: null,
      seriesName: null,
      seriesNumber: null,
      seriesTotal: null,
    });
  });

  it('is not dirty after reverting an edit, and sends nothing', () => {
    const t = setup();
    t.type('title', 'Other');
    expect(t.byTestId('edit-save').disabled).toBe(false);
    t.type('title', 'Dune');
    expect(t.byTestId('edit-save').disabled).toBe(true);
    expect(t.fixture.componentInstance.buildRequest()).toBeNull();
  });

  it('blocks an empty title locally with an inline message', () => {
    const t = setup();
    t.type('title', '   ');
    t.byTestId('edit-save').click();
    t.fixture.detectChanges();
    expect(update).not.toHaveBeenCalled();
    expect(t.input('title').getAttribute('aria-invalid')).toBe('true');
    expect(t.el.querySelector('#me-err-title')?.textContent).toContain('Title is required');
  });

  it('shows server details per field, keeps the draft, and links them via aria-describedby', () => {
    const t = setup();
    update.mockReturnValue(
      throwError(() =>
        validation(['isbn13: not a valid ISBN-13', 'seriesNumber: requires seriesName']),
      ),
    );
    t.type('isbn13', '123');
    t.byTestId('edit-save').click();
    t.fixture.detectChanges();

    expect(t.el.querySelector('#me-err-isbn')?.textContent).toContain('not a valid ISBN-13');
    expect(t.el.querySelector('#me-err-series')?.textContent).toContain('requires seriesName');
    expect(t.input('isbn13').getAttribute('aria-invalid')).toBe('true');
    expect(t.input('isbn13').getAttribute('aria-describedby')).toContain('me-err-isbn');
    expect(t.input('isbn13').value).toBe('123');
    expect(t.saved).toEqual([]);
    expect(t.byTestId('edit-save').disabled).toBe(false);
  });

  it('Esc closes straight away when clean', () => {
    const t = setup();
    t.key(t.input('title'), 'Escape');
    expect(t.closed()).toBe(1);
    expect(t.el.querySelector('[role="alertdialog"]')).toBeNull();
  });

  it('Esc asks to discard when dirty; Esc in the dialog keeps editing; Discard closes', () => {
    const t = setup();
    t.type('title', 'Changed');
    t.key(t.input('title'), 'Escape');
    expect(t.closed()).toBe(0);
    const dialog = t.el.querySelector('[role="alertdialog"]')!;
    expect(dialog).not.toBeNull();

    t.key(t.byTestId('discard-keep'), 'Escape');
    expect(t.el.querySelector('[role="alertdialog"]')).toBeNull();
    expect(t.closed()).toBe(0);
    expect(t.input('title').value).toBe('Changed');

    t.byTestId('edit-cancel').click();
    t.fixture.detectChanges();
    t.byTestId('discard-confirm').click();
    expect(t.closed()).toBe(1);
  });

  it('Ctrl+Enter saves from a field', () => {
    const t = setup();
    update.mockReturnValue(of(makeBook()));
    t.type('title', 'X');
    t.key(t.input('title'), 'Enter', { ctrlKey: true });
    expect(update).toHaveBeenCalledTimes(1);
  });

  it('lock toggles are reachable and operable from the keyboard (native buttons)', () => {
    const t = setup();
    const lock = t.el.querySelector<HTMLButtonElement>('[aria-label="Lock Tags"]')!;
    expect(lock.tagName).toBe('BUTTON');
    expect(lock.tabIndex).toBe(0);
    lock.click();
    t.fixture.detectChanges();
    expect(lock.getAttribute('aria-pressed')).toBe('true');
    expect(t.fixture.componentInstance.buildRequest()).toEqual({ tagsLocked: true });
  });

  it('merges a pushed book: untouched fields update, edited fields keep the draft', () => {
    const t = setup();
    t.type('title', 'My title');
    t.fixture.componentRef.setInput(
      'book',
      makeBook({ title: 'Server title', publisher: 'Ace', pageCount: 500 }),
    );
    t.fixture.detectChanges();
    expect(t.input('title').value).toBe('My title');
    expect(t.input('publisher').value).toBe('Ace');
    expect(t.input('pageCount').value).toBe('500');
    expect(t.fixture.componentInstance.buildRequest()).toEqual({ title: 'My title' });
  });
});

describe('BookDetailPage edit mode', () => {
  const events = new Subject<BookEvent>();
  let can: (c: string) => boolean;
  let get: ReturnType<typeof vi.fn>;
  const update = vi.fn();

  async function render() {
    TestBed.resetTestingModule();
    update.mockReset();
    TestBed.configureTestingModule({
      providers: [
        provideRouter([]),
        { provide: BooksService, useValue: { get, events: () => events } },
        { provide: AuthService, useValue: { can: (c: string) => can(c) } },
        { provide: MetadataService, useValue: { update } },
      ],
    });
    const fixture = TestBed.createComponent(BookDetailPage);
    fixture.componentRef.setInput('id', '7');
    await fixture.whenStable();
    fixture.detectChanges();
    return { fixture, el: fixture.nativeElement as HTMLElement };
  }

  beforeEach(() => {
    can = () => true;
    get = vi.fn(() => of(makeBook()));
  });

  it('hides Edit without CAN_EDIT_METADATA', async () => {
    can = (c) => c !== 'CAN_EDIT_METADATA';
    const { el } = await render();
    expect(el.querySelector('[data-testid="edit-metadata"]')).toBeNull();
  });

  it('opens the editor, applies the save result without reloading, and announces it', async () => {
    const { fixture, el } = await render();
    el.querySelector<HTMLButtonElement>('[data-testid="manage-trigger"]')!.click();
    fixture.detectChanges();
    el.querySelector<HTMLButtonElement>('[data-testid="edit-metadata"]')!.click();
    fixture.detectChanges();
    expect(el.querySelector('app-metadata-edit')).not.toBeNull();

    update.mockReturnValue(of(makeBook({ title: 'Dune Messiah', titleLocked: true })));
    const field = el.querySelector<HTMLInputElement>('input#me-title')!;
    field.value = 'Dune Messiah';
    field.dispatchEvent(new Event('input'));
    fixture.detectChanges();
    el.querySelector<HTMLButtonElement>('[data-testid="edit-save"]')!.click();
    fixture.detectChanges();

    expect(el.querySelector('app-metadata-edit')).toBeNull();
    expect(el.querySelector('h1')?.textContent).toContain('Dune Messiah');
    expect(get).toHaveBeenCalledTimes(1);
    expect(el.querySelector('[role="status"]')?.textContent).toContain('Metadata saved');
  });

  it('merges a book-update push for this book', async () => {
    const { fixture, el } = await render();
    get.mockReturnValue(of(makeBook({ title: 'Pushed' })));
    events.next({ kind: 'update', ids: [99], libraryIds: [] });
    fixture.detectChanges();
    expect(el.querySelector('h1')?.textContent).toContain('Dune');
    events.next({ kind: 'update', ids: [7], libraryIds: [1] });
    fixture.detectChanges();
    expect(el.querySelector('h1')?.textContent).toContain('Pushed');
  });
});
