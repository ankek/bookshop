import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { NEVER, Subject, of } from 'rxjs';
import { describe, expect, it } from 'vitest';

import type { Library, LibraryHealth } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { PushService } from '../../core/push/push.service';
import { BooksService } from '../../core/services/books.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { TasksService } from '../../core/services/tasks.service';
import { LibraryListPage, libraryReasons } from './library-list.page';

function library(id: number, name: string): Library {
  return {
    id,
    name,
    paths: [{ id, path: `/library/${name}` }],
    organizationMode: 'AUTO_DETECT',
    allowedFormats: [],
    formatPriority: [],
    watch: false,
    watchMode: 'AUTO',
    pollIntervalSeconds: 300,
    fileNamingPattern: null,
    scanArchives: true,
    bookCount: 32,
    createdAt: '2026-01-01T00:00:00Z',
  } as unknown as Library;
}

function health(id: number, over: Partial<LibraryHealth> = {}): LibraryHealth {
  return {
    libraryId: id,
    reachable: true,
    paths: [],
    bookCount: 32,
    fileCount: 32,
    filesByFormat: { EPUB: 32 },
    watch: { enabled: false, mode: 'AUTO', mechanism: 'OFF', fallbackReason: null },
    archives: { count: 0, unreadable: 0, encryptedEntries: 0, skippedEntries: 0, items: [] },
    duplicates: { candidateGroups: 0, candidateBooks: 0, hiddenBooks: 0 },
    ...over,
  } as LibraryHealth;
}

const BAD_ZIPS = { count: 5, unreadable: 3, encryptedEntries: 0, skippedEntries: 0, items: [] };
const DUPES = { candidateGroups: 2, candidateBooks: 4, hiddenBooks: 0 };

function setup(healths: Record<number, LibraryHealth>, names: string[], canManage = true) {
  TestBed.resetTestingModule();
  const frames = new Subject<LibraryHealth>();
  const libs = names.map((n, i) => library(i + 1, n));
  TestBed.configureTestingModule({
    providers: [
      provideRouter([]),
      {
        provide: LibrariesService,
        useValue: {
          list: () => of(libs),
          health: (id: number) => of(healths[id]),
          healthEvents: () => frames,
        },
      },
      { provide: TasksService, useValue: { events: () => NEVER, poll: () => NEVER } },
      { provide: BooksService, useValue: { events: () => NEVER } },
      { provide: PushService, useValue: { reconnected$: NEVER } },
      { provide: AuthService, useValue: { can: () => canManage } },
    ],
  });
  const f = TestBed.createComponent(LibraryListPage);
  f.detectChanges();
  return { f, frames, el: f.nativeElement as HTMLElement };
}

describe('libraryReasons', () => {
  it('is empty for a healthy library and for unknown health', () => {
    expect(libraryReasons(health(1), true)).toEqual([]);
    expect(libraryReasons(null, true)).toEqual([]);
  });

  it('orders problems before attention items', () => {
    const reasons = libraryReasons(
      health(1, { reachable: false, archives: BAD_ZIPS, duplicates: DUPES }),
      true,
    );
    expect(reasons.map((r) => r.kind)).toEqual(['unreachable', 'archives', 'duplicates']);
  });

  it('skips duplicates for non-managers', () => {
    expect(libraryReasons(health(1, { duplicates: DUPES }), false)).toEqual([]);
  });
});

describe('LibraryListPage health', () => {
  it('shows an ok status, stats row and no queue or next action for a healthy library', () => {
    const { el } = setup({ 1: health(1) }, ['Classics']);
    const card = el.querySelector('li.card') as HTMLElement;
    expect(card.getAttribute('data-health')).toBe('ok');
    expect(card.textContent).toContain('All good');
    expect(card.textContent).toContain('Books: 32');
    expect(card.textContent).toContain('Formats: EPUB 32');
    expect(card.textContent).toContain('Folders: Reachable');
    expect(el.querySelector('[data-testid="maintenance-queue"]')).toBeNull();
    expect(el.querySelector('[data-testid="next-action"]')).toBeNull();
    // Watch chip keeps its text for the e2e.
    expect(
      Array.from(el.querySelectorAll('.chip')).some((c) => c.textContent?.includes('Watch:')),
    ).toBe(true);
  });

  it('conveys status by text and icon, with the top reason and a next action', () => {
    const { f, el } = setup({ 1: health(1, { archives: BAD_ZIPS }) }, ['Zips']);
    const card = el.querySelector('li.card') as HTMLElement;
    expect(card.getAttribute('data-health')).toBe('attention');
    const status = card.querySelector('[data-testid="library-health-status"]') as HTMLElement;
    expect(status.textContent).toContain('Needs attention');
    expect(status.textContent).toContain('3 unreadable ZIPs');
    expect(status.querySelector('[aria-hidden="true"]')).not.toBeNull();
    const next = card.querySelector('[data-testid="next-action"]') as HTMLButtonElement;
    expect(next.textContent).toContain('Show archive problems');
    const toggle = card.querySelector('app-archives-health button') as HTMLButtonElement;
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    next.click();
    f.detectChanges();
    expect(toggle.getAttribute('aria-expanded')).toBe('true');
  });

  it('marks an unreachable folder as a problem with a Check folders action', () => {
    const { el } = setup({ 1: health(1, { reachable: false }) }, ['Gone']);
    const card = el.querySelector('li.card') as HTMLElement;
    expect(card.getAttribute('data-health')).toBe('problem');
    expect(card.textContent).toContain('Folder not reachable');
    expect(card.querySelector('[data-testid="next-action"]')?.textContent).toContain(
      'Check folders',
    );
  });

  it('makes the duplicates link primary when duplicates are the top reason, without a second entry', () => {
    const { el } = setup({ 1: health(1, { duplicates: DUPES }) }, ['Dupes']);
    const links = Array.from(el.querySelectorAll('li.card a')).filter((a) =>
      a.getAttribute('href')?.endsWith('/duplicates'),
    );
    expect(links.length).toBe(1);
    expect(links[0].classList.contains('btn-primary')).toBe(true);
    expect(el.querySelector('li.card')?.textContent).toContain('2 possible duplicates');
  });

  it('lists reasons across libraries in the Needs attention queue, hidden when none', () => {
    const { f, el } = setup(
      { 1: health(1, { duplicates: DUPES }), 2: health(2), 3: health(3, { archives: BAD_ZIPS }) },
      ['Classics Library', 'Fine', 'Zips'],
    );
    const queue = el.querySelector('[data-testid="maintenance-queue"]') as HTMLElement;
    expect(queue.textContent).toContain('Review 2 duplicates — Classics Library');
    expect(queue.textContent).toContain('Show 3 unreadable ZIPs — Zips');
    expect(queue.querySelector('a')?.getAttribute('href')).toBe('/libraries/1/duplicates');
    const open = queue.querySelector('button') as HTMLButtonElement;
    open.click();
    f.detectChanges();
    const toggles = el.querySelectorAll('li.card app-archives-health button');
    expect(toggles[toggles.length - 1].getAttribute('aria-expanded')).toBe('true');
  });

  it('offers one consistent action group and no separate Duplicates link', () => {
    const { el } = setup({ 1: health(1, { duplicates: DUPES }) }, ['Dupes']);
    const group = el.querySelector('li.card .actions') as HTMLElement;
    const names = Array.from(group.querySelectorAll('button, a')).map((n) => n.textContent?.trim());
    expect(names).toContain('Scan now');
    expect(names).toContain('Browse');
    expect(names).toContain('Settings');
    expect(names).not.toContain('Duplicates');
    expect(group.querySelectorAll('.btn-ghost').length).toBe(0);
  });

  it('updates the card when a health frame arrives', () => {
    const { f, frames, el } = setup({ 1: health(1) }, ['Live']);
    expect(el.querySelector('li.card')?.getAttribute('data-health')).toBe('ok');
    frames.next(health(1, { archives: BAD_ZIPS }));
    f.detectChanges();
    expect(el.querySelector('li.card')?.getAttribute('data-health')).toBe('attention');
    expect(el.querySelector('[data-testid="maintenance-queue"]')).not.toBeNull();
  });
});
