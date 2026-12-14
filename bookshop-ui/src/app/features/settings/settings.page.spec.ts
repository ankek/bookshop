import { TestBed } from '@angular/core/testing';
import { Observable, of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../../core/api/api';
import { AppSettings, UpdateSettingsRequest } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { ProvidersService } from '../../core/services/providers.service';
import { SettingsService } from '../../core/services/settings.service';
import { MetadataSettings } from '../../core/api/metadata.types';
import { METADATA_GROUPS, FieldPriority } from '../../core/api/metadata.types';
import { SettingsPage } from './settings.page';

const stored: AppSettings = {
  appName: 'BookShop',
  defaultPageSize: 20,
  runtime: {
    version: '1.0.0',
    readOnlyStorage: false,
    libraryRoot: '/library',
    importRoot: '/import',
  },
};

class SettingsStub {
  updates: UpdateSettingsRequest[] = [];
  failWith: ApiError | null = null;

  get(): Observable<AppSettings> {
    return of(structuredClone(stored));
  }

  update(body: UpdateSettingsRequest): Observable<AppSettings> {
    this.updates.push(body);
    if (this.failWith) return throwError(() => this.failWith);
    return of({ ...structuredClone(stored), ...body } as AppSettings);
  }
}

function build(): {
  page: SettingsPage;
  api: SettingsStub;
  reloadPublic: ReturnType<typeof vi.fn>;
} {
  const api = new SettingsStub();
  const reloadPublic = vi.fn(() => of({}));

  TestBed.configureTestingModule({
    providers: [
      { provide: SettingsService, useValue: api },
      { provide: AuthService, useValue: { loadPublicSettings: reloadPublic } },
    ],
  });

  const page = TestBed.runInInjectionContext(() => new SettingsPage());
  return { page, api, reloadPublic };
}

describe('SettingsPage', () => {
  let page: SettingsPage;
  let api: SettingsStub;
  let reloadPublic: ReturnType<typeof vi.fn>;

  beforeEach(() => {
    TestBed.resetTestingModule();
    ({ page, api, reloadPublic } = build());
  });

  it('loads the stored settings into the form', () => {
    expect(page.appName).toBe('BookShop');
    expect(page.defaultPageSize).toBe(20);
    expect(page.settings()?.runtime.libraryRoot).toBe('/library');
  });

  it('is not dirty until something actually changes', () => {
    expect(page.dirty()).toBe(false);
    page.appName = 'BookShop';
    expect(page.dirty()).toBe(false);
    page.appName = 'Renamed';
    expect(page.dirty()).toBe(true);
  });

  it('ignores surrounding whitespace when deciding whether anything changed', () => {
    page.appName = '  BookShop  ';
    expect(page.dirty()).toBe(false);
  });

  // The client duplicates the server's bounds only to spare a round trip; the
  // server stays the check that matters (§7.6).
  it('mirrors the server bounds on the app name', () => {
    page.appName = '   ';
    expect(page.nameError()).toContain('must not be empty');

    page.appName = 'x'.repeat(65);
    expect(page.nameError()).toContain('64');

    page.appName = 'x'.repeat(64);
    expect(page.nameError()).toBeNull();
  });

  it('mirrors the server bounds on the page size', () => {
    page.defaultPageSize = 0;
    expect(page.pageSizeError()).toContain('between 1 and 200');

    page.defaultPageSize = 201;
    expect(page.pageSizeError()).toContain('between 1 and 200');

    page.defaultPageSize = 20.5;
    expect(page.pageSizeError()).toContain('whole number');

    page.defaultPageSize = null;
    expect(page.pageSizeError()).toContain('whole number');

    page.defaultPageSize = 200;
    expect(page.pageSizeError()).toBeNull();
  });

  // The partial-update contract: omitting a field means "leave it alone", so
  // sending every field would make two administrators editing different
  // settings overwrite each other (§7.6).
  it('sends only the field that changed', () => {
    page.appName = 'Anton’s Library';
    page.save();

    expect(api.updates).toEqual([{ appName: 'Anton’s Library' }]);
  });

  it('sends both fields when both changed, and neither when neither did', () => {
    page.appName = 'Renamed';
    page.defaultPageSize = 50;
    page.save();
    expect(api.updates).toEqual([{ appName: 'Renamed', defaultPageSize: 50 }]);

    api.updates = [];
    page.save();
    expect(api.updates).toEqual([]);
  });

  it('refuses to send a value the server would reject', () => {
    page.defaultPageSize = 9999;
    page.save();
    expect(api.updates).toEqual([]);
  });

  it('refreshes the public subset after a rename so the rail and tab follow', () => {
    page.appName = 'Renamed';
    page.save();

    expect(reloadPublic).toHaveBeenCalledOnce();
    expect(page.saved()).toBe(true);
    expect(page.dirty()).toBe(false);
  });

  it('surfaces a rejection and leaves the form as the administrator typed it', () => {
    api.failWith = new ApiError('VALIDATION_FAILED', 'Invalid settings', 400, [
      'appName must not be empty',
    ]);

    page.appName = 'Renamed';
    page.save();

    expect(page.error()?.code).toBe('VALIDATION_FAILED');
    expect(page.saved()).toBe(false);
    expect(page.appName).toBe('Renamed');
    // Still dirty: the change was never accepted, so it is still pending.
    expect(page.dirty()).toBe(true);
  });

  it('reverts to what is stored', () => {
    page.appName = 'Renamed';
    page.defaultPageSize = 99;

    page.revert(page.settings()!);

    expect(page.appName).toBe('BookShop');
    expect(page.defaultPageSize).toBe(20);
    expect(page.dirty()).toBe(false);
  });

  it('omits unchanged fields from the update', () => {
    page.appName = 'Renamed';
    page.save();

    expect(api.updates).toEqual([{ appName: 'Renamed' }]);
  });
});

describe('SettingsPage > metadata section', () => {
  const priority = Object.fromEntries(
    METADATA_GROUPS.map((g) => [g, ['openlibrary', 'googlebooks']]),
  ) as FieldPriority;
  const metadata: MetadataSettings = {
    providers: [
      { id: 'openlibrary', enabled: true, rateLimitPerSec: 1, apiKeySet: false },
      { id: 'googlebooks', enabled: true, rateLimitPerSec: 2, apiKeySet: false },
    ],
    fieldPriority: priority,
    autoEnrichNewBooks: false,
    autoApplyThreshold: 80,
    defaultReplaceMode: 'FILL_GAPS',
  };

  function render(withMetadata: boolean) {
    TestBed.resetTestingModule();
    const api = new SettingsStub();
    const body: AppSettings = withMetadata ? { ...stored, metadata } : stored;
    api.get = () => of(structuredClone(body));
    TestBed.configureTestingModule({
      providers: [
        { provide: SettingsService, useValue: api },
        { provide: AuthService, useValue: { loadPublicSettings: () => of({}) } },
        { provide: ProvidersService, useValue: { status: () => of([]) } },
      ],
    });
    const fixture = TestBed.createComponent(SettingsPage);
    fixture.detectChanges();
    return { fixture, el: fixture.nativeElement as HTMLElement, api };
  }

  it('hosts the settings-metadata section when the server sends a metadata block', () => {
    const { el } = render(true);
    expect(el.querySelector('[data-testid="settings-metadata"]')).not.toBeNull();
    expect(el.querySelector('#settings-metadata h2')?.textContent?.trim()).toBe('Metadata');
  });

  it('omits the section when there is no metadata block', () => {
    const { el } = render(false);
    expect(el.querySelector('[data-testid="settings-metadata"]')).toBeNull();
  });

  it('merges a metadata save without touching unsaved application fields', () => {
    const { fixture } = render(true);
    const page = fixture.componentInstance;
    page.appName = 'Typed but not saved';
    page.onMetadataSaved({ ...stored, metadata: { ...metadata, autoApplyThreshold: 95 } });
    expect(page.settings()?.metadata?.autoApplyThreshold).toBe(95);
    expect(page.settings()?.appName).toBe('BookShop');
    expect(page.appName).toBe('Typed but not saved');
  });
});
