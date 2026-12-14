import { Component, signal } from '@angular/core';
import { TestBed } from '@angular/core/testing';
import { beforeEach, describe, expect, it } from 'vitest';

import type {
  DuplicateGroup,
  DuplicateMember,
  DuplicateView,
} from '../../core/api/duplicates.types';
import { DuplicateGroupCard } from './duplicate-group-card.component';

function member(id: number, over: Partial<DuplicateMember> = {}): DuplicateMember {
  return {
    bookId: id,
    title: `Book ${id}`,
    authors: ['Ann Author'],
    seriesNumber: null,
    language: 'en',
    fileType: 'EPUB',
    sizeBytes: 2048,
    inArchive: false,
    archiveName: null,
    drm: false,
    isbn13: null,
    reasons: ['ISBN13'],
    differentIsbn: false,
    hidden: false,
    readStatusCount: 0,
    coverUrl: null,
    ...over,
  };
}

function group(over: Partial<DuplicateGroup> = {}): DuplicateGroup {
  return {
    id: 'g1',
    confidence: 'HIGH',
    suggestedKeeperId: 1,
    keeperId: null,
    keeperDeleted: false,
    members: [member(1), member(2, { fileType: 'PDF' })],
    hiddenCount: 0,
    ...over,
  };
}

@Component({
  selector: 'app-host',
  imports: [DuplicateGroupCard],
  template: `
    <app-duplicate-group-card
      [group]="group()"
      [mode]="mode()"
      [selected]="selected()"
      [keeperId]="keeper()"
      (selectedChange)="events.push('select:' + $event)"
      (keeperChange)="keeper.set($event); events.push('keeper:' + $event)"
      (hide)="events.push('hide')"
      (dismiss)="events.push('dismiss')"
      (unhide)="events.push('unhide')"
      (undismiss)="events.push('undismiss')"
      (makeKeeper)="events.push('make:' + $event)"
    />
  `,
})
class Host {
  readonly group = signal(group());
  readonly mode = signal<DuplicateView>('candidates');
  readonly selected = signal(false);
  readonly keeper = signal<number | null>(null);
  events: string[] = [];
}

describe('DuplicateGroupCard', () => {
  let host: Host;
  let el: HTMLElement;
  let fixture: ReturnType<typeof TestBed.createComponent<Host>>;
  const q = <T extends HTMLElement>(id: string) => el.querySelector<T>(`[data-testid="${id}"]`);

  beforeEach(() => {
    TestBed.resetTestingModule();
    fixture = TestBed.createComponent(Host);
    host = fixture.componentInstance;
    el = fixture.nativeElement;
    fixture.detectChanges();
  });

  it('is an article labelled by the keeper title', () => {
    const article = el.querySelector('article')!;
    const heading = el.querySelector(`#${article.getAttribute('aria-labelledby')}`);
    expect(heading?.textContent).toContain('Book 1');
  });

  it('checks the suggested keeper radio and labels every radio with title and format', () => {
    expect(q<HTMLInputElement>('keeper-1')!.checked).toBe(true);
    expect(q<HTMLInputElement>('keeper-2')!.checked).toBe(false);
    expect(q('keeper-2')!.getAttribute('aria-label')).toBe('Keep this copy: Book 2, PDF');
    expect(el.textContent).toContain('Suggested keeper');
    expect(el.querySelectorAll('input[type=radio]')).toHaveLength(2);
  });

  it('emits the chosen keeper and prefers the keeperId input', () => {
    q<HTMLInputElement>('keeper-2')!.click();
    expect(host.events).toContain('keeper:2');
    fixture.detectChanges();
    expect(q<HTMLInputElement>('keeper-2')!.checked).toBe(true);
    expect(el.querySelector('h2')!.textContent).toContain('Book 2');
  });

  it('emits select, hide and dismiss from the candidates controls', () => {
    q<HTMLInputElement>('group-select-g1')!.click();
    q('group-hide-g1')!.click();
    q('group-dismiss-g1')!.click();
    expect(host.events).toEqual(['select:true', 'hide', 'dismiss']);
  });

  it('shows the union of reasons once, in the header, not per copy', () => {
    host.group.set(
      group({
        members: [member(1), member(2, { reasons: ['ISBN13', 'TITLE_AUTHORS'] })],
      }),
    );
    fixture.detectChanges();
    const reasons = q('group-reasons')!;
    expect(reasons.textContent).toContain('Same ISBN');
    expect(reasons.textContent).toContain('Same title and authors');
    expect(el.textContent!.match(/Same ISBN/g)).toHaveLength(1);
    expect(el.querySelector('thead')!.textContent).not.toContain('Same ISBN');
  });

  it('warns about a different ISBN once, with text', () => {
    expect(q('different-isbn')).toBeNull();
    host.group.set(
      group({ members: [member(1, { differentIsbn: true }), member(2, { differentIsbn: true })] }),
    );
    fixture.detectChanges();
    expect(el.querySelectorAll('[data-testid="different-isbn"]')).toHaveLength(1);
    expect(q('different-isbn')!.textContent).toContain('Different ISBN');
  });

  it('renders a real table with a caption, column and row headers, keeper column first', () => {
    host.group.set(
      group({
        members: [member(1), member(2, { fileType: 'PDF', sizeBytes: 9999 })],
        suggestedKeeperId: 2,
      }),
    );
    fixture.detectChanges();
    expect(el.querySelector('table caption')!.textContent).toContain('Compare copies of');
    const cols = el.querySelectorAll('thead th[scope="col"]');
    expect(cols).toHaveLength(2);
    expect(cols[0].getAttribute('data-testid')).toBe('member-2');
    const rowHeads = [...el.querySelectorAll('tbody th[scope="row"]')].map((t) =>
      t.textContent!.trim(),
    );
    expect(rowHeads).toContain('Format');
    expect(rowHeads).toContain('Size');
  });

  it('marks differing cells with hidden "differs" text and leaves equal cells alone', () => {
    host.group.set(
      group({
        members: [
          member(1, { drm: true, inArchive: true, archiveName: 'box.zip', readStatusCount: 3 }),
          member(2, { fileType: 'PDF' }),
        ],
      }),
    );
    fixture.detectChanges();
    const row = (label: string) =>
      [...el.querySelectorAll('tbody tr')].find(
        (tr) => tr.querySelector('th')!.textContent!.trim() === label,
      )!;
    const format = row('Format');
    expect(format.querySelectorAll('td.differs')).toHaveLength(2);
    expect(format.querySelector('td .sr-only')!.textContent).toContain('Differs');
    const text = el.textContent!;
    expect(text).toContain('In archive: box.zip');
    expect(text).toContain('Loose file');
    expect(text).toContain('3 users');
    expect(row('Language').querySelector('.differs')).toBeNull();
    expect(row('Language').querySelector('.sr-only')).toBeNull();
  });

  it('hides equal rows by default when more than four are equal, and the toggle brings them back', () => {
    // Only the format differs: 7 rows equal.
    expect(q('only-differences')).not.toBeNull();
    const labels = () => [...el.querySelectorAll('tbody th')].map((t) => t.textContent!.trim());
    expect(labels()).toEqual(['Format']);
    q<HTMLInputElement>('only-differences')!.click();
    fixture.detectChanges();
    expect(labels().length).toBe(8);
  });

  it('shows every row and no toggle when all rows differ or all are equal', () => {
    host.group.set(group({ members: [member(1), member(2)] }));
    fixture.detectChanges();
    expect(q('only-differences')).toBeNull();
    expect(el.querySelectorAll('tbody tr')).toHaveLength(8);
  });

  it('tags the suggested copy and explains the suggestion', () => {
    host.group.set(
      group({
        members: [member(1, { sizeBytes: 4096 }), member(2, { drm: true, sizeBytes: 100 })],
      }),
    );
    fixture.detectChanges();
    expect(q('member-1')!.textContent).toContain('Suggested keeper');
    expect(q('why-keeper')!.textContent!.trim()).toBe('Suggested: no DRM \u00b7 largest file');
  });

  it('falls back to the library order when nothing distinguishes the suggestion', () => {
    expect(q('why-keeper')!.textContent).toContain(
      "Suggested by the library's format order and metadata completeness.",
    );
  });

  it('shows the cover only when there is one', () => {
    expect(el.querySelector('img')).toBeNull();
    host.group.set(group({ members: [member(1, { coverUrl: '/c/1.jpg' }), member(2)] }));
    fixture.detectChanges();
    expect(el.querySelectorAll('img')).toHaveLength(1);
  });

  it('hidden mode: no radios, unhide, make keeper, removed-keeper note', () => {
    host.group.set(
      group({
        keeperId: 1,
        keeperDeleted: true,
        members: [member(1), member(2, { hidden: true })],
      }),
    );
    host.mode.set('hidden');
    fixture.detectChanges();
    expect(el.querySelector('input[type=radio]')).toBeNull();
    expect(q('keeper-removed')).not.toBeNull();
    q('group-unhide-g1')!.click();
    q('make-keeper-2')!.click();
    expect(host.events).toEqual(['unhide', 'make:2']);
    expect(el.textContent).toContain('Keeper');
    expect(el.querySelector('[data-testid="why-keeper"]')).toBeNull();
  });

  it('dismissed mode offers Undo only', () => {
    host.mode.set('dismissed');
    fixture.detectChanges();
    expect(q('group-select-g1')).toBeNull();
    expect(q('group-hide-g1')).toBeNull();
    q('group-undismiss-g1')!.click();
    expect(host.events).toEqual(['undismiss']);
  });
});
