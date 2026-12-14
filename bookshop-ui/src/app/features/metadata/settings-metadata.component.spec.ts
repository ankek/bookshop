import { TestBed } from '@angular/core/testing';
import { Observable, of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it } from 'vitest';

import { ApiError } from '../../core/api/api';
import {
  FieldPriority,
  METADATA_GROUPS,
  MetadataSettings,
  ProviderHealth,
} from '../../core/api/metadata.types';
import { AppSettings, UpdateSettingsRequest } from '../../core/api/types';
import { ProvidersService } from '../../core/services/providers.service';
import { SettingsService } from '../../core/services/settings.service';
import { SettingsMetadataComponent } from './settings-metadata.component';

function priority(): FieldPriority {
  const p = Object.fromEntries(
    METADATA_GROUPS.map((g) => [g, ['openlibrary', 'googlebooks']]),
  ) as FieldPriority;
  p.tags = [];
  return p;
}

function stored(over: Partial<MetadataSettings> = {}): MetadataSettings {
  return {
    providers: [
      { id: 'openlibrary', enabled: true, rateLimitPerSec: 1, apiKeySet: false },
      { id: 'googlebooks', enabled: true, rateLimitPerSec: 2, apiKeySet: false },
    ],
    fieldPriority: priority(),
    autoEnrichNewBooks: false,
    autoApplyThreshold: 80,
    defaultReplaceMode: 'FILL_GAPS',
    ...over,
  };
}

const HEALTH: ProviderHealth[] = [
  {
    id: 'openlibrary',
    enabled: true,
    circuit: 'CLOSED',
    lastSuccessAt: '2026-11-01T10:00:00Z',
    lastErrorAt: null,
    lastError: null,
    requests24h: 12,
    failures24h: 0,
  },
  {
    id: 'googlebooks',
    enabled: false,
    circuit: 'OPEN',
    lastSuccessAt: null,
    lastErrorAt: '2026-11-01T11:00:00Z',
    lastError: 'HTTP_429',
    requests24h: 5,
    failures24h: 5,
  },
];

class SettingsStub {
  updates: UpdateSettingsRequest[] = [];
  failWith: ApiError | null = null;
  /** What the server would answer with: the request merged onto `current`. */
  current: MetadataSettings = stored();

  update(body: UpdateSettingsRequest): Observable<AppSettings> {
    this.updates.push(body);
    if (this.failWith) return throwError(() => this.failWith);
    const m = body.metadata ?? {};
    this.current = {
      ...this.current,
      providers: this.current.providers.map((p) => {
        const u = m.providers?.find((x) => x.id === p.id);
        if (!u) return p;
        return {
          ...p,
          enabled: u.enabled ?? p.enabled,
          rateLimitPerSec: u.rateLimitPerSec ?? p.rateLimitPerSec,
          apiKeySet: u.apiKey === undefined ? p.apiKeySet : u.apiKey !== '',
        };
      }),
      fieldPriority: { ...this.current.fieldPriority, ...m.fieldPriority },
      autoApplyThreshold: m.autoApplyThreshold ?? this.current.autoApplyThreshold,
      defaultReplaceMode: m.defaultReplaceMode ?? this.current.defaultReplaceMode,
      autoEnrichNewBooks: m.autoEnrichNewBooks ?? this.current.autoEnrichNewBooks,
    };
    return of({ metadata: this.current } as AppSettings);
  }
}

class ProvidersStub {
  calls = 0;
  result: Observable<ProviderHealth[]> = of(HEALTH);
  status(): Observable<ProviderHealth[]> {
    this.calls++;
    return this.result;
  }
}

async function setup(initial: MetadataSettings = stored()) {
  TestBed.resetTestingModule();
  const api = new SettingsStub();
  api.current = initial;
  const providers = new ProvidersStub();
  TestBed.configureTestingModule({
    providers: [
      { provide: SettingsService, useValue: api },
      { provide: ProvidersService, useValue: providers },
    ],
  });
  const fixture = TestBed.createComponent(SettingsMetadataComponent);
  fixture.componentRef.setInput('settings', initial);
  const savedEvents: AppSettings[] = [];
  fixture.componentInstance.settingsSaved.subscribe((s) => savedEvents.push(s));
  fixture.detectChanges();
  await fixture.whenStable();
  fixture.detectChanges();
  const el = fixture.nativeElement as HTMLElement;
  const q = <T extends HTMLElement = HTMLElement>(id: string) =>
    el.querySelector<T>(`[data-testid="${id}"]`);
  const flush = async () => {
    fixture.detectChanges();
    await fixture.whenStable();
    fixture.detectChanges();
  };
  const type = (id: string, value: string) => {
    const input = q<HTMLInputElement>(id)!;
    input.value = value;
    input.dispatchEvent(new Event('input'));
    fixture.detectChanges();
  };
  const click = async (id: string) => {
    q<HTMLButtonElement>(id)!.click();
    await flush();
  };
  const submit = async () => {
    q('settings-metadata')!.dispatchEvent(new Event('submit', { cancelable: true }));
    await flush();
  };
  const order = (group: string) =>
    Array.from(el.querySelectorAll(`[data-testid="priority-${group}"] li .name`)).map((n) =>
      n.textContent?.trim(),
    );
  return { fixture, el, api, providers, savedEvents, q, type, click, submit, flush, order };
}

describe('SettingsMetadataComponent', () => {
  beforeEach(() => TestBed.resetTestingModule());

  it('renders providers, status table, priority lists, threshold, mode and auto-enrich', async () => {
    const { q, el } = await setup();
    expect(q('provider-openlibrary')).not.toBeNull();
    expect(q('provider-googlebooks-enabled')).not.toBeNull();
    expect(q<HTMLInputElement>('provider-googlebooks-rate')!.value).toBe('2');
    expect(q<HTMLInputElement>('metadata-threshold')!.value).toBe('80');
    expect(q<HTMLSelectElement>('metadata-default-mode')!.value).toBe('FILL_GAPS');
    expect(q<HTMLInputElement>('metadata-auto-enrich')!.checked).toBe(false);
    expect(q('metadata-auto-privacy')!.textContent).toMatch(/Privacy/);
    // 12 groups: tags is never configurable.
    expect(el.querySelectorAll('[data-testid^="priority-"][role="group"]').length).toBe(12);
    expect(q('priority-tags')).toBeNull();
    expect(q('status-googlebooks-circuit')!.textContent?.trim()).toBe('Open');
    expect(q('status-openlibrary-circuit')!.textContent?.trim()).toBe('Closed');
    expect(q('status-googlebooks')!.textContent).toContain('HTTP_429');
    expect(q('status-googlebooks')!.textContent).toContain('Disabled');
  });

  it('only Google Books has an API key control', async () => {
    const { q } = await setup();
    expect(q('provider-googlebooks-key-input')).not.toBeNull();
    expect(q('provider-openlibrary-key-input')).toBeNull();
  });

  describe('API key (write-only)', () => {
    it('shows a masked, empty field when no key is set', async () => {
      const { q } = await setup();
      const input = q<HTMLInputElement>('provider-googlebooks-key-input')!;
      expect(input.type).toBe('password');
      expect(input.value).toBe('');
      expect(input.autocomplete).toBe('new-password');
    });

    it('with a key set shows "Key set" with Replace and Clear and no input', async () => {
      const s = stored();
      s.providers[1].apiKeySet = true;
      const { q, el } = await setup(s);
      expect(q('provider-googlebooks-key-set')!.textContent?.trim()).toBe('Key set');
      expect(q('provider-googlebooks-key-input')).toBeNull();
      // Accessible names contain the visible text (WCAG 2.5.3).
      expect(q('provider-googlebooks-key-replace')!.getAttribute('aria-label')).toContain(
        q('provider-googlebooks-key-replace')!.textContent!.trim(),
      );
      expect(q('provider-googlebooks-key-clear')!.getAttribute('aria-label')).toContain(
        q('provider-googlebooks-key-clear')!.textContent!.trim(),
      );
      expect(el.querySelectorAll('input[type="password"]').length).toBe(0);
    });

    it('sets a key, sends it once, and never echoes it afterwards', async () => {
      const { q, type, submit, api, el, fixture, savedEvents } = await setup();
      type('provider-googlebooks-key-input', 'AIza-secret-123');
      expect(q<HTMLButtonElement>('metadata-save')!.disabled).toBe(false);
      await submit();

      expect(api.updates).toEqual([
        { metadata: { providers: [{ id: 'googlebooks', apiKey: 'AIza-secret-123' }] } },
      ]);
      expect(savedEvents).toHaveLength(1);
      expect(q('provider-googlebooks-key-set')).not.toBeNull();
      expect(q('provider-googlebooks-key-input')).toBeNull();
      expect(el.innerHTML).not.toContain('AIza-secret-123');
      expect(JSON.stringify(fixture.componentInstance.drafts())).not.toContain('AIza-secret-123');
      expect(q('metadata-saved')).not.toBeNull();
    });

    it('Replace opens an empty field, focuses it, and Cancel goes back without sending anything', async () => {
      const s = stored();
      s.providers[1].apiKeySet = true;
      const { q, click, fixture, api } = await setup(s);
      await click('provider-googlebooks-key-replace');
      const input = q<HTMLInputElement>('provider-googlebooks-key-input')!;
      expect(input.value).toBe('');
      expect(document.activeElement).toBe(input);
      expect(fixture.componentInstance.dirty()).toBe(false);

      await click('provider-googlebooks-key-cancel');
      expect(q('provider-googlebooks-key-set')).not.toBeNull();
      expect(document.activeElement).toBe(q('provider-googlebooks-key-replace'));
      expect(api.updates).toEqual([]);
    });

    it('Clear is applied on Save and sends the documented empty string', async () => {
      const s = stored();
      s.providers[1].apiKeySet = true;
      const { q, click, submit, api } = await setup(s);
      await click('provider-googlebooks-key-clear');
      expect(q('provider-googlebooks-key-pending')).not.toBeNull();
      expect(document.activeElement).toBe(q('provider-googlebooks-key-undo'));
      await submit();
      expect(api.updates).toEqual([
        { metadata: { providers: [{ id: 'googlebooks', apiKey: '' }] } },
      ]);
      // The server now reports no key, so the empty password field is back.
      expect(q('provider-googlebooks-key-input')).not.toBeNull();
    });

    it('Undo cancels a pending clear', async () => {
      const s = stored();
      s.providers[1].apiKeySet = true;
      const { q, click, fixture } = await setup(s);
      await click('provider-googlebooks-key-clear');
      expect(fixture.componentInstance.dirty()).toBe(true);
      await click('provider-googlebooks-key-undo');
      expect(fixture.componentInstance.dirty()).toBe(false);
      expect(q('provider-googlebooks-key-set')).not.toBeNull();
    });

    it('an untouched key field sends no apiKey', async () => {
      const { type, submit, api } = await setup();
      type('provider-googlebooks-rate', '3');
      await submit();
      expect(api.updates).toEqual([
        { metadata: { providers: [{ id: 'googlebooks', rateLimitPerSec: 3 }] } },
      ]);
    });
  });

  describe('field priority reorder', () => {
    it('uses native buttons named for provider and field, disabled at the ends', async () => {
      const { q, order } = await setup();
      expect(order('title')).toEqual(['Open Library', 'Google Books']);
      const up = q<HTMLButtonElement>('priority-title-openlibrary-up')!;
      const down = q<HTMLButtonElement>('priority-title-googlebooks-down')!;
      expect(up.tagName).toBe('BUTTON');
      expect(up.disabled).toBe(true);
      expect(down.disabled).toBe(true);
      expect(up.getAttribute('aria-label')).toBe('Move up Open Library in Title priority');
      expect(q('priority-title-openlibrary-down')!.getAttribute('aria-label')).toBe(
        'Move down Open Library in Title priority',
      );
      expect(up.tabIndex).toBe(0);
    });

    it('Move down reorders, announces, and keeps focus on the moved item (now at the end: its Move up)', async () => {
      const { q, click, order } = await setup();
      await click('priority-title-openlibrary-down');
      expect(order('title')).toEqual(['Google Books', 'Open Library']);
      expect(q('metadata-settings-live')!.textContent?.trim()).toBe(
        'Moved Open Library to position 2 of 2 in Title priority',
      );
      expect(q<HTMLButtonElement>('priority-title-openlibrary-down')!.disabled).toBe(true);
      expect(q<HTMLButtonElement>('priority-title-googlebooks-up')!.disabled).toBe(true);
      expect(document.activeElement).toBe(q('priority-title-openlibrary-up'));
    });

    it('Move up reorders back and the unchanged order is not dirty', async () => {
      const { q, click, order, fixture } = await setup();
      await click('priority-title-openlibrary-down');
      expect(fixture.componentInstance.dirty()).toBe(true);
      await click('priority-title-openlibrary-up');
      expect(order('title')).toEqual(['Open Library', 'Google Books']);
      expect(q('metadata-settings-live')!.textContent?.trim()).toBe(
        'Moved Open Library to position 1 of 2 in Title priority',
      );
      expect(fixture.componentInstance.dirty()).toBe(false);
    });

    it('moves within three providers keep focus on the same-direction button mid-list', async () => {
      const three = stored();
      three.providers.push({ id: 'extra', enabled: true, rateLimitPerSec: 1, apiKeySet: false });
      three.fieldPriority.description = ['openlibrary', 'googlebooks', 'extra'];
      const { q, click, order } = await setup(three);
      await click('priority-description-extra-up');
      expect(order('description')).toEqual(['Open Library', 'extra', 'Google Books']);
      expect(document.activeElement).toBe(q('priority-description-extra-up'));
    });

    it('saves the whole priority map and only changed groups matter for dirtiness', async () => {
      const { click, submit, api } = await setup();
      await click('priority-cover-googlebooks-up');
      await submit();
      expect(api.updates).toHaveLength(1);
      const sent = api.updates[0].metadata!.fieldPriority!;
      expect(sent.cover).toEqual(['googlebooks', 'openlibrary']);
      expect(sent.title).toEqual(['openlibrary', 'googlebooks']);
      expect(Object.keys(api.updates[0].metadata!)).toEqual(['fieldPriority']);
    });
  });

  describe('validation and save', () => {
    it('is not dirty and Save is disabled until something changes', async () => {
      const { q, fixture } = await setup();
      expect(fixture.componentInstance.dirty()).toBe(false);
      expect(q<HTMLButtonElement>('metadata-save')!.disabled).toBe(true);
    });

    it('rejects a threshold outside 50-100 and disables Save', async () => {
      const { q, type, fixture } = await setup();
      for (const bad of ['49', '101', '', '75.5']) {
        type('metadata-threshold', bad);
        expect(q<HTMLButtonElement>('metadata-save')!.disabled).toBe(true);
        expect(q('metadata-threshold')!.getAttribute('aria-invalid')).toBe('true');
      }
      for (const good of ['50', '100', '90']) {
        type('metadata-threshold', good);
        expect(fixture.componentInstance.thresholdInvalid()).toBe(false);
      }
    });

    it('rejects a rate outside 0.1-10 with a message naming the provider', async () => {
      const { q, type } = await setup();
      type('provider-openlibrary-rate', '11');
      expect(q<HTMLButtonElement>('metadata-save')!.disabled).toBe(true);
      expect(q('metadata-validation')!.textContent).toContain('Open Library');
      type('provider-openlibrary-rate', '0.1');
      expect(q('metadata-validation')).toBeNull();
    });

    it('sends only what changed and announces the result', async () => {
      const { q, type, click, submit, api, savedEvents } = await setup();
      type('metadata-threshold', '90');
      const mode = q<HTMLSelectElement>('metadata-default-mode')!;
      mode.value = 'OVERWRITE';
      mode.dispatchEvent(new Event('change'));
      const auto = q<HTMLInputElement>('metadata-auto-enrich')!;
      auto.checked = true;
      auto.dispatchEvent(new Event('change'));
      const enabled = q<HTMLInputElement>('provider-openlibrary-enabled')!;
      enabled.checked = false;
      enabled.dispatchEvent(new Event('change'));
      await click('metadata-save');

      expect(api.updates).toEqual([
        {
          metadata: {
            providers: [{ id: 'openlibrary', enabled: false }],
            autoApplyThreshold: 90,
            defaultReplaceMode: 'OVERWRITE',
            autoEnrichNewBooks: true,
          },
        },
      ]);
      expect(savedEvents).toHaveLength(1);
      expect(q('metadata-settings-live')!.textContent?.trim()).toBe('Metadata settings saved');
      expect(submit).toBeDefined();
    });

    it('refreshes the status table after a save', async () => {
      const { type, submit, providers } = await setup();
      const before = providers.calls;
      type('metadata-threshold', '70');
      await submit();
      expect(providers.calls).toBe(before + 1);
    });

    it('shows a server rejection inline and keeps the edits', async () => {
      const { q, type, submit, api, fixture } = await setup();
      api.failWith = new ApiError('VALIDATION_FAILED', 'threshold out of range', 400);
      type('metadata-threshold', '60');
      await submit();
      expect(q('metadata-settings-error')!.textContent).toContain('threshold out of range');
      expect(q('metadata-settings-error')!.getAttribute('role')).toBe('alert');
      expect(fixture.componentInstance.threshold()).toBe(60);
      expect(fixture.componentInstance.dirty()).toBe(true);
    });

    it('Revert restores the stored values', async () => {
      const { q, type, click, fixture } = await setup();
      type('metadata-threshold', '60');
      await click('metadata-revert');
      expect(q<HTMLInputElement>('metadata-threshold')!.value).toBe('80');
      expect(fixture.componentInstance.dirty()).toBe(false);
    });

    it('an identical block re-emitted by the host does not wipe unsaved edits', async () => {
      const { type, fixture, flush } = await setup();
      type('metadata-threshold', '60');
      fixture.componentRef.setInput('settings', structuredClone(stored()));
      await flush();
      expect(fixture.componentInstance.threshold()).toBe(60);
    });
  });

  describe('provider status failures are non-blocking', () => {
    it('403 shows an inline administrators-only note and the settings still render', async () => {
      TestBed.resetTestingModule();
      const providers = new ProvidersStub();
      providers.result = throwError(() => new ApiError('FORBIDDEN', 'no', 403));
      TestBed.configureTestingModule({
        providers: [
          { provide: SettingsService, useValue: new SettingsStub() },
          { provide: ProvidersService, useValue: providers },
        ],
      });
      const fixture = TestBed.createComponent(SettingsMetadataComponent);
      fixture.componentRef.setInput('settings', stored());
      fixture.detectChanges();
      await fixture.whenStable();
      fixture.detectChanges();
      const el = fixture.nativeElement as HTMLElement;
      const note = el.querySelector('[data-testid="provider-status-error"]')!;
      expect(note.textContent).toContain('only available to administrators');
      expect(el.querySelector('[data-testid="provider-status-table"]')).toBeNull();
      expect(el.querySelector('[data-testid="provider-openlibrary"]')).not.toBeNull();
    });

    it('any other failure shows the generic note, and Refresh status retries', async () => {
      const { q, providers, click, flush } = await setup();
      providers.result = throwError(() => new ApiError('INTERNAL_ERROR', 'boom', 500));
      await click('provider-status-refresh');
      expect(q('provider-status-error')!.textContent).toContain('could not be loaded');
      providers.result = of(HEALTH);
      await click('provider-status-refresh');
      await flush();
      expect(q('provider-status-error')).toBeNull();
      expect(q('provider-status-table')).not.toBeNull();
    });
  });
});
