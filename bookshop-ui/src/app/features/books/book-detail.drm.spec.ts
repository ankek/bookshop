import { provideHttpClient } from '@angular/common/http';
import { provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { of } from 'rxjs';
import { beforeEach, describe, expect, it } from 'vitest';

import { Book, BookFile } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { BooksService } from '../../core/services/books.service';
import { BookDetailPage } from './book-detail.page';

function file(id: number, drmProtected: boolean): BookFile {
  return {
    id,
    fileName: `book-${id}.epub`,
    fileSubPath: `a/book-${id}.epub`,
    fileType: 'EPUB',
    sizeBytes: 1024,
    primary: id === 1,
    drmProtected,
    archiveEntryPath: null,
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

async function render(files: BookFile[]): Promise<HTMLElement> {
  TestBed.resetTestingModule();
  TestBed.configureTestingModule({
    providers: [
      provideHttpClient(),
      provideHttpClientTesting(),
      provideRouter([]),
      { provide: BooksService, useValue: { get: () => of(book(files)) } },
      { provide: AuthService, useValue: { can: () => true } },
    ],
  });
  const fixture = TestBed.createComponent(BookDetailPage);
  fixture.componentRef.setInput('id', '7');
  await fixture.whenStable();
  fixture.detectChanges();
  return fixture.nativeElement as HTMLElement;
}

function downloadButtons(el: HTMLElement): HTMLButtonElement[] {
  return [...el.querySelectorAll<HTMLButtonElement>('tbody button')].filter(
    (b) => b.textContent?.trim() === 'Download',
  );
}

describe('BookDetailPage DRM badge', () => {
  beforeEach(() => TestBed.resetTestingModule());

  it('badges a protected file, with a described-by text, and keeps its download button', async () => {
    const el = await render([file(1, true)]);
    const badge = el.querySelector('[data-testid="drm-badge"]');

    expect(badge?.textContent?.trim()).toBe('DRM-protected');
    expect(badge?.tagName).toBe('SPAN');
    const descId = badge?.getAttribute('aria-describedby') ?? '';
    expect(el.querySelector(`#${descId}`)?.textContent).toContain('may not open in every reader');
    expect(downloadButtons(el)).toHaveLength(1);
    expect(downloadButtons(el)[0].disabled).toBe(false);
  });

  it('does not badge an unprotected file, and its download button is the same', async () => {
    const el = await render([file(1, false)]);

    expect(el.querySelector('[data-testid="drm-badge"]')).toBeNull();
    expect(downloadButtons(el)).toHaveLength(1);
    expect(downloadButtons(el)[0].disabled).toBe(false);
  });

  it('badges only the protected file of several', async () => {
    const el = await render([file(1, false), file(2, true)]);

    expect(el.querySelectorAll('[data-testid="drm-badge"]')).toHaveLength(1);
    expect(downloadButtons(el)).toHaveLength(2);
  });
});
