import { provideHttpClient } from '@angular/common/http';
import { provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { Book, BookFile } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { BooksService } from '../../core/services/books.service';
import { BookDetailPage } from './book-detail.page';

function file(id: number, entry: string | null): BookFile {
  return {
    id,
    fileName: `book-${id}.epub`,
    fileSubPath: entry ? 'shelf/Pack One.zip' : `shelf/book-${id}.epub`,
    fileType: 'EPUB',
    sizeBytes: 1024,
    primary: id === 1,
    drmProtected: false,
    archiveEntryPath: entry,
  };
}

function book(files: BookFile[]): Book {
  return {
    id: 7,
    libraryId: 1,
    metadata: {
      title: 'Dune',
      authors: [],
      categories: [],
      tags: [],
    } as unknown as Book['metadata'],
    files,
    deleted: false,
    addedAt: '2026-09-14T21:42:00Z',
    readStatus: 'UNREAD',
    hiddenCopyCount: 0,
  };
}

async function render(files: BookFile[], remove = vi.fn(() => of(undefined))) {
  TestBed.resetTestingModule();
  TestBed.configureTestingModule({
    providers: [
      provideHttpClient(),
      provideHttpClientTesting(),
      provideRouter([]),
      { provide: BooksService, useValue: { get: () => of(book(files)), remove } },
      { provide: AuthService, useValue: { can: () => true } },
    ],
  });
  const fixture = TestBed.createComponent(BookDetailPage);
  fixture.componentRef.setInput('id', '7');
  await fixture.whenStable();
  fixture.detectChanges();
  return { fixture, el: fixture.nativeElement as HTMLElement, remove };
}

function openDelete(fixture: { componentInstance: BookDetailPage; detectChanges(): void }) {
  fixture.componentInstance.confirming.set(true);
  fixture.detectChanges();
}

describe('BookDetailPage archive indicator', () => {
  beforeEach(() => TestBed.resetTestingModule());

  it('badges an archive entry with the archive base name and describes the full path', async () => {
    const { el } = await render([file(1, 'inner/dir/Dune.epub')]);
    const badge = el.querySelector('[data-testid="archive-badge"]');

    expect(badge?.textContent?.trim()).toBe('in Pack One.zip');
    expect(badge?.getAttribute('tabindex')).toBe('0');
    expect(badge?.getAttribute('title')).toBe('inner/dir/Dune.epub');
    expect(badge?.querySelector('svg')?.getAttribute('aria-hidden')).toBe('true');
    const descId = badge?.getAttribute('aria-describedby') ?? '';
    expect(el.querySelector(`#${descId}`)?.textContent).toContain('inner/dir/Dune.epub');
    expect(el.querySelector(`#${descId}`)?.textContent).toContain('Pack One.zip');
  });

  it('does not badge a loose file', async () => {
    const { el } = await render([file(1, null)]);
    expect(el.querySelector('[data-testid="archive-badge"]')).toBeNull();
  });

  it('badges only the entry file of a mixed book', async () => {
    const { el } = await render([file(1, null), file(2, 'a.epub')]);
    expect(el.querySelectorAll('[data-testid="archive-badge"]')).toHaveLength(1);
  });
});

describe('BookDetailPage delete dialog with archive files', () => {
  beforeEach(() => TestBed.resetTestingModule());

  it('disables "Also delete files" with a described-by explanation, keeping Remove', async () => {
    const { fixture, el } = await render([file(1, null), file(2, 'a.epub')]);
    openDelete(fixture);

    const box = el.querySelector<HTMLInputElement>('[data-testid="delete-files"]');
    expect(box?.disabled).toBe(true);
    const note = el.querySelector('#delete-archive-note');
    expect(box?.getAttribute('aria-describedby')).toBe('delete-archive-note');
    expect(note?.textContent).toContain('ZIP');
    const remove = [...el.querySelectorAll<HTMLButtonElement>('.dialog .btn-danger')];
    expect(remove).toHaveLength(1);
    expect(remove[0].disabled).toBe(false);
  });

  it('leaves the checkbox enabled when no file is an archive entry', async () => {
    const { fixture, el } = await render([file(1, null)]);
    openDelete(fixture);

    expect(el.querySelector<HTMLInputElement>('[data-testid="delete-files"]')?.disabled).toBe(
      false,
    );
    expect(el.querySelector('#delete-archive-note')).toBeNull();
  });

  it('maps 409 ARCHIVE_ENTRY_NOT_DELETABLE to the same explanation and keeps the dialog', async () => {
    const remove = vi.fn(() =>
      throwError(() => ({ status: 409, code: 'ARCHIVE_ENTRY_NOT_DELETABLE' })),
    );
    const { fixture, el } = await render([file(1, null)], remove);
    openDelete(fixture);
    fixture.componentInstance.deleteFiles.set(true);
    fixture.detectChanges();

    el.querySelector<HTMLButtonElement>('.dialog .btn-danger')?.click();
    fixture.detectChanges();

    expect(remove).toHaveBeenCalledWith(7, true);
    expect(el.querySelector('.dialog')).not.toBeNull();
    expect(el.querySelector('#delete-archive-note')).not.toBeNull();
    expect(el.querySelector<HTMLInputElement>('[data-testid="delete-files"]')?.disabled).toBe(true);
    expect(fixture.componentInstance.error()).toBeNull();
  });
});
