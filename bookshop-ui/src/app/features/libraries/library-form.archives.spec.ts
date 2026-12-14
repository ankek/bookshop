import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { Observable, Subject, of } from 'rxjs';
import { beforeEach, describe, expect, it } from 'vitest';

import { CreateLibraryRequest, Library, LibraryHealth } from '../../core/api/types';
import { LibrariesService } from '../../core/services/libraries.service';
import { LibraryFormPage } from './library-form.page';

const library: Library = {
  id: 7,
  name: 'Fiction',
  paths: [{ id: 1, path: 'fiction' }],
  organizationMode: 'AUTO_DETECT',
  allowedFormats: ['EPUB'],
  formatPriority: ['EPUB'],
  watch: false,
  watchMode: 'AUTO',
  pollIntervalSeconds: 300,
  fileNamingPattern: null,
  scanArchives: true,
  bookCount: 3,
  createdAt: '2026-01-01T00:00:00Z',
};

function healthOf(count: number): LibraryHealth {
  return {
    libraryId: 7,
    reachable: true,
    paths: [],
    bookCount: 3,
    fileCount: 3,
    filesByFormat: {},
    watch: { enabled: false, mode: 'AUTO', mechanism: 'OFF', fallbackReason: null },
    archives: { count, unreadable: 0, encryptedEntries: 0, skippedEntries: 0, items: [] },
    duplicates: { candidateGroups: 0, candidateBooks: 0, hiddenBooks: 0 },
  };
}

class Stub {
  sent: CreateLibraryRequest[] = [];
  scans: number[] = [];
  health$: Observable<LibraryHealth> = of(healthOf(4));
  get(): Observable<Library> {
    return of(structuredClone(library));
  }
  health(): Observable<LibraryHealth> {
    return this.health$;
  }
  healthEvents(): Observable<LibraryHealth> {
    return new Subject<LibraryHealth>();
  }
  update(_id: number, body: CreateLibraryRequest): Observable<Library> {
    this.sent.push(body);
    return of(library);
  }
  create(body: CreateLibraryRequest): Observable<Library> {
    this.sent.push(body);
    return of(library);
  }
  scan(id: number): Observable<unknown> {
    this.scans.push(id);
    return of({});
  }
}

function build(id?: string) {
  const api = new Stub();
  return { api, ...mount(api, id) };
}

function mount(api: Stub, id?: string) {
  TestBed.configureTestingModule({
    providers: [
      { provide: LibrariesService, useValue: api },
      provideRouter([{ path: 'libraries', children: [] }]),
    ],
  });
  const fixture = TestBed.createComponent(LibraryFormPage);
  if (id) fixture.componentRef.setInput('id', id);
  fixture.detectChanges();
  const el = fixture.nativeElement as HTMLElement;
  const box = () => el.querySelector<HTMLInputElement>('input[name="scanArchives"]')!;
  const dialog = () => el.querySelector<HTMLElement>('[aria-labelledby="archives-confirm-title"]');
  const click = (text: string) => {
    const b = [...el.querySelectorAll('button')].find((x) => x.textContent?.includes(text))!;
    b.click();
    fixture.detectChanges();
  };
  const uncheck = () => {
    box().checked = false;
    box().dispatchEvent(new Event('change'));
    fixture.detectChanges();
  };
  return { fixture, page: fixture.componentInstance, el, box, dialog, click, uncheck };
}

describe('LibraryFormPage scan archives', () => {
  beforeEach(() => TestBed.resetTestingModule());

  it('is pre-checked on create, described by its help text, and sent as scanArchives', () => {
    const { page, api, box, el } = build();
    expect(box().checked).toBe(true);
    expect(box().getAttribute('aria-describedby')).toBe('archives-help');
    expect(el.querySelector('#archives-help')?.textContent).toContain('extracted');
    expect(el.querySelector('label.checkbox span')).toBeTruthy();
    page.name = 'New';
    page.save();
    expect(api.sent[0].scanArchives).toBe(true);
  });

  it('creating with the box unchecked needs no confirm and sends false', () => {
    const { page, api, uncheck, dialog } = build();
    uncheck();
    expect(dialog()).toBeNull();
    page.name = 'New';
    page.save();
    expect(api.sent[0].scanArchives).toBe(false);
  });

  it('loads the saved value on edit', () => {
    const { page, box } = build('7');
    expect(page.scanArchives()).toBe(true);
    expect(box().checked).toBe(true);
  });

  it('asks before un-checking on edit and names the archive count', () => {
    const { uncheck, dialog } = build('7');
    uncheck();
    expect(dialog()).not.toBeNull();
    expect(dialog()!.textContent).toContain('4 archives');
  });

  it('uses the generic wording when health failed, and still allows disabling', () => {
    const api = new Stub();
    api.health$ = new Observable((s) => s.error(new Error('down')));
    const { uncheck, dialog, click, page } = mount(api, '7');
    uncheck();
    expect(dialog()!.textContent).not.toContain('archives are in this library');
    expect(dialog()!.textContent).toContain('Books inside ZIP archives will be hidden');
    click('Stop scanning archives');
    expect(page.scanArchives()).toBe(false);
  });

  it('cancel restores the box and returns focus to it', () => {
    const { uncheck, dialog, click, box, page, el } = build('7');
    document.body.appendChild(el);
    uncheck();
    click('Keep scanning archives');
    expect(dialog()).toBeNull();
    expect(box().checked).toBe(true);
    expect(page.scanArchives()).toBe(true);
    expect(document.activeElement).toBe(box());
    el.remove();
  });

  it('Esc cancels the confirm', () => {
    const { uncheck, dialog, fixture, box, page } = build('7');
    uncheck();
    dialog()!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
    fixture.detectChanges();
    expect(dialog()).toBeNull();
    expect(box().checked).toBe(true);
    expect(page.scanArchives()).toBe(true);
  });

  it('confirming sends scanArchives false in the PUT body and offers Scan now', () => {
    const { page, api, uncheck, click, el, fixture } = build('7');
    uncheck();
    click('Stop scanning archives');
    page.save();
    fixture.detectChanges();
    expect(api.sent[0].scanArchives).toBe(false);
    expect(el.textContent).toContain('takes effect at the next scan');
    click('Scan now');
    expect(api.scans).toEqual([7]);
  });

  it('does not offer Scan now when the flag did not change', () => {
    const { page, el, fixture } = build('7');
    page.save();
    fixture.detectChanges();
    expect(el.textContent).not.toContain('Scan now');
  });
});
