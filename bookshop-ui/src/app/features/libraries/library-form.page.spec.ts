import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { Observable, Subject, of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it } from 'vitest';

import { ApiError } from '../../core/api/api';
import {
  CreateLibraryRequest,
  Library,
  LibraryHealth,
  LibraryWatchHealth,
} from '../../core/api/types';
import { EN } from '../../core/i18n/locales/en';
import { LibrariesService } from '../../core/services/libraries.service';
import { LibraryFormPage } from './library-form.page';
import { isMassDisappearance, mechanismKey, reasonKey } from './watch-health';

const library: Library = {
  id: 7,
  name: 'Fiction',
  paths: [{ id: 1, path: 'fiction' }],
  organizationMode: 'AUTO_DETECT',
  allowedFormats: ['EPUB'],
  formatPriority: ['EPUB'],
  watch: true,
  watchMode: 'POLL',
  pollIntervalSeconds: 120,
  fileNamingPattern: null,
  scanArchives: false,
  bookCount: 3,
  createdAt: '2026-01-01T00:00:00Z',
};

const off: LibraryWatchHealth = {
  enabled: false,
  mode: 'AUTO',
  mechanism: 'OFF',
  fallbackReason: null,
};

function healthOf(watch: LibraryWatchHealth, reachable = true): LibraryHealth {
  return {
    libraryId: 7,
    reachable,
    paths: [],
    bookCount: 3,
    fileCount: 3,
    filesByFormat: {},
    watch,
    archives: { count: 0, unreadable: 0, encryptedEntries: 0, skippedEntries: 0, items: [] },
    duplicates: { candidateGroups: 0, candidateBooks: 0, hiddenBooks: 0 },
  };
}

class Stub {
  sent: CreateLibraryRequest[] = [];
  pushed = new Subject<LibraryHealth>();
  healthResult: Observable<LibraryHealth> = of(healthOf(off));
  failWith: ApiError | null = null;

  get(): Observable<Library> {
    return of(structuredClone(library));
  }
  health(): Observable<LibraryHealth> {
    return this.healthResult;
  }
  healthEvents(): Observable<LibraryHealth> {
    return this.pushed;
  }
  update(_id: number, body: CreateLibraryRequest): Observable<Library> {
    this.sent.push(body);
    return this.failWith ? throwError(() => this.failWith) : of(library);
  }
  create(body: CreateLibraryRequest): Observable<Library> {
    this.sent.push(body);
    return of(library);
  }
}

function build(id?: string): {
  page: LibraryFormPage;
  api: Stub;
} {
  const api = new Stub();
  TestBed.configureTestingModule({
    providers: [
      { provide: LibrariesService, useValue: api },
      provideRouter([{ path: 'libraries', children: [] }]),
    ],
  });
  const fixture = TestBed.createComponent(LibraryFormPage);
  if (id) fixture.componentRef.setInput('id', id);
  fixture.detectChanges();
  return { page: fixture.componentInstance, api };
}

describe('LibraryFormPage watch settings', () => {
  beforeEach(() => TestBed.resetTestingModule());

  it('loads watch, mode and interval from the library', () => {
    const { page } = build('7');
    expect(page.watch()).toBe(true);
    expect(page.watchMode()).toBe('POLL');
    expect(page.pollInterval()).toBe(120);
  });

  it('saves the watch fields instead of resetting watch to false', () => {
    const { page, api } = build('7');
    page.save();
    expect(api.sent[0]).toMatchObject({ watch: true, watchMode: 'POLL', pollIntervalSeconds: 120 });
  });

  it('defaults a new library to not watching, AUTO, 300 s', () => {
    const { page, api } = build();
    page.name = 'New';
    page.save();
    expect(api.sent[0]).toMatchObject({
      watch: false,
      watchMode: 'AUTO',
      pollIntervalSeconds: 300,
    });
  });

  it('refuses an interval below 60 while watching, and ignores it when not watching', () => {
    const { page, api } = build('7');
    page.pollInterval.set(30);
    expect(page.pollValid()).toBe(false);
    expect(page.valid()).toBe(false);
    page.save();
    expect(api.sent).toHaveLength(0);

    page.pollInterval.set(60.5);
    expect(page.pollValid()).toBe(false);
    page.pollInterval.set(60);
    expect(page.valid()).toBe(true);

    page.pollInterval.set(10);
    page.watch.set(false);
    expect(page.valid()).toBe(true);
  });

  it('shows the server validation error', () => {
    const { page, api } = build('7');
    api.failWith = { status: 400, code: 'VALIDATION_FAILED', message: 'bad' } as ApiError;
    page.save();
    expect(page.error()).toBe(api.failWith);
    expect(page.busy()).toBe(false);
  });

  it('shows health from REST and follows pushed updates for this library only', () => {
    const { page, api } = build('7');
    expect(page.health()).toEqual(off);

    const latched: LibraryWatchHealth = {
      enabled: true,
      mode: 'AUTO',
      mechanism: 'POLL',
      fallbackReason: 'MASS_DISAPPEARANCE',
    };
    api.pushed.next({ ...healthOf(latched, false), libraryId: 8 });
    expect(page.health()).toEqual(off);
    api.pushed.next(healthOf(latched, false));
    expect(page.health()).toEqual(latched);
  });

  it('flags a failed health fetch', () => {
    const api = new Stub();
    api.healthResult = throwError(() => new Error('x'));
    TestBed.configureTestingModule({
      providers: [
        { provide: LibrariesService, useValue: api },
        provideRouter([{ path: 'libraries', children: [] }]),
      ],
    });
    const fixture = TestBed.createComponent(LibraryFormPage);
    fixture.componentRef.setInput('id', '7');
    fixture.detectChanges();
    expect(fixture.componentInstance.healthFailed()).toBe(true);
  });

  it('renders accessible controls, health and the re-added-as-new-book help line', () => {
    const api = new Stub();
    api.healthResult = of(
      healthOf(
        { enabled: true, mode: 'AUTO', mechanism: 'POLL', fallbackReason: 'MASS_DISAPPEARANCE' },
        false,
      ),
    );
    TestBed.configureTestingModule({
      providers: [
        { provide: LibrariesService, useValue: api },
        provideRouter([{ path: 'libraries', children: [] }]),
      ],
    });
    const fixture = TestBed.createComponent(LibraryFormPage);
    fixture.componentRef.setInput('id', '7');
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    const text = el.textContent ?? '';

    expect(el.querySelector('fieldset legend')?.textContent).toContain(EN['watch.title']);
    for (const name of ['watch', 'watchMode', 'pollIntervalSeconds']) {
      const control = el.querySelector(`[name="${name}"]`);
      expect(control, name).not.toBeNull();
      expect(control?.closest('label'), name).not.toBeNull();
    }
    expect(text).toContain(EN['watch.help.returning']);
    expect(text).toContain(EN['watch.reason.mass_disappearance']);
    expect(text).toContain(EN['watch.massDisappearance.action']);
    expect(text).toContain('MASS_DISAPPEARANCE');
    expect(el.querySelector('[role="status"]')).not.toBeNull();
  });

  it('disables mode and interval while watch is off', () => {
    const api = new Stub();
    TestBed.configureTestingModule({
      providers: [
        { provide: LibrariesService, useValue: api },
        provideRouter([{ path: 'libraries', children: [] }]),
      ],
    });
    const fixture = TestBed.createComponent(LibraryFormPage);
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    return fixture.whenStable().then(() => {
      fixture.detectChanges();
      expect((el.querySelector('[name="watchMode"]') as HTMLSelectElement).disabled).toBe(true);
      expect((el.querySelector('[name="pollIntervalSeconds"]') as HTMLInputElement).disabled).toBe(
        true,
      );
    });
  });
});

describe('watch health helpers', () => {
  it('maps mechanisms and reasons to catalog keys that exist', () => {
    const mk = (mechanism: string, fallbackReason: string | null): LibraryWatchHealth => ({
      enabled: true,
      mode: 'AUTO',
      mechanism,
      fallbackReason,
    });
    const keys = [
      mechanismKey(mk('OFF', null)),
      mechanismKey(mk('INOTIFY', null)),
      mechanismKey(mk('POLL', null)),
      reasonKey(mk('POLL', 'INOTIFY_LIMIT')),
      reasonKey(mk('POLL', 'UNSUPPORTED_FS')),
      reasonKey(mk('POLL', 'WATCHER_ERROR')),
      reasonKey(mk('POLL', 'MASS_DISAPPEARANCE')),
      reasonKey(mk('POLL', 'SOMETHING_NEW')),
    ];
    for (const key of keys) expect(EN[key as string], key as string).toBeTruthy();
    expect(reasonKey(mk('POLL', null))).toBeNull();
    expect(isMassDisappearance(mk('POLL', 'MASS_DISAPPEARANCE'))).toBe(true);
    expect(isMassDisappearance(undefined)).toBe(false);
  });
});
