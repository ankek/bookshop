import { provideHttpClient } from '@angular/common/http';
import { provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { Router, provideRouter } from '@angular/router';
import { of } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { BookCopy } from '../../core/api/duplicates.types';
import { Book } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { BooksService } from '../../core/services/books.service';
import { DownloadService } from '../../core/services/download.service';
import { DuplicatesService } from '../../core/services/duplicates.service';
import { BookDetailPage } from './book-detail.page';

const copy: BookCopy = {
  bookId: 9,
  title: 'Dune (PDF)',
  authors: [],
  fileType: 'PDF',
  sizeBytes: 2048,
  inArchive: true,
  archiveName: 'pack.zip',
  drm: true,
  files: [
    {
      id: 90,
      fileName: 'dune.pdf',
      fileSubPath: 'pack.zip',
      fileType: 'PDF',
      sizeBytes: 2048,
      primary: true,
      drmProtected: true,
      archiveEntryPath: 'dune.pdf',
    },
  ],
};

function book(hiddenCopyCount: number): Book {
  return {
    id: 7,
    libraryId: 3,
    metadata: {
      title: 'Dune',
      authors: [],
      categories: [],
      tags: [],
    } as unknown as Book['metadata'],
    files: [],
    deleted: false,
    addedAt: '2026-09-14T21:42:00Z',
    readStatus: 'UNREAD',
    hiddenCopyCount,
  };
}

interface Setup {
  el: HTMLElement;
  fixture: ReturnType<typeof TestBed.createComponent<BookDetailPage>>;
  downloads: { file: ReturnType<typeof vi.fn> };
  duplicates: { setKeeper: ReturnType<typeof vi.fn>; unhide: ReturnType<typeof vi.fn> };
}

async function render(count: number, perms: string[]): Promise<Setup> {
  TestBed.resetTestingModule();
  const downloads = { file: vi.fn(() => of(undefined)) };
  const result = { hidden: 1, unchanged: 0, groups: 1, hiddenIds: [] };
  const duplicates = {
    copies: vi.fn(() => of([copy])),
    setKeeper: vi.fn(() => of(result)),
    unhide: vi.fn(() => of(result)),
  };
  TestBed.configureTestingModule({
    providers: [
      provideHttpClient(),
      provideHttpClientTesting(),
      provideRouter([]),
      { provide: BooksService, useValue: { get: () => of(book(count)) } },
      { provide: AuthService, useValue: { can: (p: string) => perms.includes(p) } },
      { provide: DownloadService, useValue: downloads },
      { provide: DuplicatesService, useValue: duplicates },
    ],
  });
  const fixture = TestBed.createComponent(BookDetailPage);
  fixture.componentRef.setInput('id', '7');
  await fixture.whenStable();
  fixture.detectChanges();
  await fixture.whenStable();
  fixture.detectChanges();
  return { el: fixture.nativeElement as HTMLElement, fixture, downloads, duplicates };
}

const q = (el: HTMLElement, id: string) =>
  el.querySelector<HTMLButtonElement>(`[data-testid="${id}"]`);

describe('BookDetailPage other copies', () => {
  beforeEach(() => TestBed.resetTestingModule());

  it('shows neither badge nor panel without hidden copies', async () => {
    const { el } = await render(0, ['CAN_DOWNLOAD', 'CAN_MANAGE_LIBRARY']);
    expect(q(el, 'copies-badge')).toBeNull();
    expect(q(el, 'other-copies')).toBeNull();
  });

  it('lists the copy with format, size, archive and DRM chip, and a plural badge', async () => {
    const { el } = await render(2, ['CAN_DOWNLOAD']);
    expect(q(el, 'copies-badge')?.textContent?.trim()).toBe('2 other copies');
    const row = q(el, 'copy-9');
    expect(row?.textContent).toContain('PDF');
    expect(row?.textContent).toContain('2.0 KB');
    expect(q(el, 'copy-archive')?.textContent).toContain('pack.zip');
    expect(q(el, 'copy-drm')).not.toBeNull();
  });

  it('downloads with the keeper id and hides managers-only buttons for a plain user', async () => {
    const { el, downloads } = await render(1, ['CAN_DOWNLOAD']);
    q(el, 'copy-download')?.click();
    expect(downloads.file).toHaveBeenCalledWith(9, 90, 'dune.pdf', 7);
    expect(q(el, 'copy-make-keeper')).toBeNull();
    expect(q(el, 'copy-unhide')).toBeNull();
  });

  it('hides Download without CAN_DOWNLOAD', async () => {
    const { el } = await render(1, []);
    expect(q(el, 'copy-download')).toBeNull();
  });

  it('shows manager buttons and confirms before unhiding; Cancel and Escape do nothing', async () => {
    const { el, fixture, duplicates } = await render(1, ['CAN_MANAGE_LIBRARY']);
    const unhide = q(el, 'copy-unhide')!;
    unhide.click();
    fixture.detectChanges();
    expect(q(el, 'copies-confirm')).not.toBeNull();
    expect(duplicates.unhide).not.toHaveBeenCalled();

    q(el, 'copies-confirm')!.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }),
    );
    fixture.detectChanges();
    expect(q(el, 'copies-confirm')).toBeNull();

    unhide.click();
    fixture.detectChanges();
    q(el, 'copies-confirm-ok')!.click();
    expect(duplicates.unhide).toHaveBeenCalledWith(3, [9]);
  });

  it('makes a copy the kept one after confirming', async () => {
    const { el, fixture, duplicates } = await render(1, ['CAN_MANAGE_LIBRARY']);
    const navigate = vi.spyOn(TestBed.inject(Router), 'navigate').mockResolvedValue(true);
    q(el, 'copy-make-keeper')!.click();
    fixture.detectChanges();
    q(el, 'copies-confirm-ok')!.click();
    expect(duplicates.setKeeper).toHaveBeenCalledWith(9);
    expect(navigate).toHaveBeenCalledWith(['/books', 9], { replaceUrl: true });
    fixture.detectChanges();
    expect(fixture.nativeElement.textContent).toContain('Kept copy changed.');
  });
});
