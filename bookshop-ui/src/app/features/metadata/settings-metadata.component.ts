import { DatePipe } from '@angular/common';
import {
  ChangeDetectionStrategy,
  Component,
  Injector,
  afterNextRender,
  computed,
  effect,
  inject,
  input,
  output,
  signal,
} from '@angular/core';

import { ApiError } from '../../core/api/api';
import {
  FieldPriority,
  METADATA_GROUPS,
  MetadataGroup,
  MetadataProviderUpdate,
  MetadataSettings,
  MetadataSettingsUpdate,
  ProviderHealth,
  ReplaceMode,
} from '../../core/api/metadata.types';
import { AppSettings } from '../../core/api/types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { ProvidersService } from '../../core/services/providers.service';
import { SettingsService } from '../../core/services/settings.service';
import { FIELD_LABEL_KEYS } from './lock-toggle.component';

export const MIN_RATE = 0.1;
export const MAX_RATE = 10;
export const MIN_THRESHOLD = 50;
export const MAX_THRESHOLD = 100;

/** Providers that accept an API key (`apiKey` is Google Books only, settings-providers.md). */
const KEY_PROVIDERS: readonly string[] = ['googlebooks'];

/** Literal keys so the catalog-coverage spec can see them. */
const PROVIDER_NAME_KEYS: Record<string, string> = {
  openlibrary: 'metadata.settings.provider.openlibrary',
  googlebooks: 'metadata.settings.provider.googlebooks',
};

const CIRCUIT_KEYS = {
  CLOSED: 'metadata.settings.status.circuit.CLOSED',
  OPEN: 'metadata.settings.status.circuit.OPEN',
} as const;

const MODE_OPTIONS: { value: ReplaceMode; key: string }[] = [
  { value: 'FILL_GAPS', key: 'metadata.settings.mode.FILL_GAPS' },
  { value: 'OVERWRITE', key: 'metadata.settings.mode.OVERWRITE' },
];

/** Groups with a priority list. `tags` is always empty because providers never write tags. */
export const PRIORITY_GROUPS: readonly MetadataGroup[] = METADATA_GROUPS.filter(
  (group) => group !== 'tags',
);

type KeyMode = 'keep' | 'replace' | 'clear';

interface ProviderDraft {
  id: string;
  enabled: boolean;
  /** null while the field is empty or not a number. */
  rate: number | null;
  apiKeySet: boolean;
  keyMode: KeyMode;
  /** Write-only: typed by the administrator, never filled from the server, dropped after a save. */
  apiKey: string;
}

/**
 * Settings > Metadata (surface 8). Hosted by the settings page, which passes the `metadata`
 * block and receives the saved settings. It owns its own Save so the application form and
 * this one never block each other.
 *
 * - The API key is write-only. The field is never prefilled; once a key is set the row shows
 *   "Key set" with Replace / Clear (Clear sends `""` on Save), and the typed value is wiped
 *   after every save.
 * - Field priority is a reorderable list with Move up / Move down buttons (no drag needed).
 *   Each move is announced in a polite live region, and focus stays on the moved item's
 *   button (or its opposite when the item reaches an end, where the pressed one is disabled).
 * - Provider status comes from `/metadata/providers`; a failure there (403 for a non-admin,
 *   endpoint down) is an inline note and never blocks the settings.
 */
@Component({
  selector: 'app-settings-metadata',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe, DatePipe],
  template: `
    <form
      class="card card-pad stack"
      id="settings-metadata"
      data-testid="settings-metadata"
      aria-labelledby="settings-metadata-title"
      (submit)="save($event)"
    >
      <div class="stack" style="gap: 4px">
        <h2 id="settings-metadata-title">{{ 'metadata.settings.title' | t }}</h2>
        <p class="muted" style="margin: 0">{{ 'metadata.settings.intro' | t }}</p>
      </div>

      <p class="sr-only" role="status" aria-live="polite" data-testid="metadata-settings-live">
        {{ live() }}
      </p>

      <!-- Providers -->
      <div class="stack">
        <h3>{{ 'metadata.settings.providers.title' | t }}</h3>
        @for (p of drafts(); track p.id) {
          <fieldset class="provider" [attr.data-testid]="'provider-' + p.id">
            <legend>{{ providerName(p.id) }}</legend>
            <div class="provider-row">
              <label class="checkbox">
                <input
                  type="checkbox"
                  [checked]="p.enabled"
                  [attr.aria-label]="
                    'metadata.settings.provider.enabled.label' | t: { provider: providerName(p.id) }
                  "
                  [attr.data-testid]="'provider-' + p.id + '-enabled'"
                  (change)="patch(p.id, { enabled: $any($event.target).checked })"
                />
                <span>{{ 'metadata.settings.provider.enabled' | t }}</span>
              </label>

              <div class="field rate">
                <label [attr.for]="'rate-' + p.id" class="label">{{
                  'metadata.settings.provider.rate' | t
                }}</label>
                <input
                  type="number"
                  step="0.1"
                  inputmode="decimal"
                  [id]="'rate-' + p.id"
                  [min]="minRate"
                  [max]="maxRate"
                  [value]="p.rate ?? ''"
                  [class.invalid]="rateInvalid(p)"
                  [attr.aria-invalid]="rateInvalid(p) ? 'true' : null"
                  [attr.aria-describedby]="'rate-hint-' + p.id"
                  [attr.data-testid]="'provider-' + p.id + '-rate'"
                  (input)="setRate(p.id, $any($event.target).value)"
                />
                <span class="hint" [id]="'rate-hint-' + p.id">{{
                  'metadata.settings.provider.rate.hint' | t
                }}</span>
              </div>
            </div>

            @if (supportsKey(p.id)) {
              <div class="field key">
                @if (p.keyMode === 'clear') {
                  <div class="row">
                    <span class="hint" [attr.data-testid]="'provider-' + p.id + '-key-pending'">{{
                      'metadata.settings.key.pendingClear' | t
                    }}</span>
                    <button
                      type="button"
                      class="btn btn-ghost btn-sm"
                      [attr.aria-label]="
                        'metadata.settings.key.undo.label' | t: { provider: providerName(p.id) }
                      "
                      [attr.data-testid]="'provider-' + p.id + '-key-undo'"
                      (click)="setKeyMode(p.id, 'keep', 'provider-' + p.id + '-key-clear')"
                    >
                      {{ 'metadata.settings.key.undo' | t }}
                    </button>
                  </div>
                } @else if (p.apiKeySet && p.keyMode === 'keep') {
                  <span class="label">{{ 'metadata.settings.key.label' | t }}</span>
                  <div class="row">
                    <span
                      class="status status-ok"
                      [attr.data-testid]="'provider-' + p.id + '-key-set'"
                      >{{ 'metadata.settings.key.set' | t }}</span
                    >
                    <button
                      type="button"
                      class="btn btn-secondary btn-sm"
                      [attr.aria-label]="
                        'metadata.settings.key.replace.label' | t: { provider: providerName(p.id) }
                      "
                      [attr.data-testid]="'provider-' + p.id + '-key-replace'"
                      (click)="setKeyMode(p.id, 'replace', 'provider-' + p.id + '-key-input')"
                    >
                      {{ 'metadata.settings.key.replace' | t }}
                    </button>
                    <button
                      type="button"
                      class="btn btn-ghost btn-sm"
                      [attr.aria-label]="
                        'metadata.settings.key.clear.label' | t: { provider: providerName(p.id) }
                      "
                      [attr.data-testid]="'provider-' + p.id + '-key-clear'"
                      (click)="setKeyMode(p.id, 'clear', 'provider-' + p.id + '-key-undo')"
                    >
                      {{ 'metadata.settings.key.clear' | t }}
                    </button>
                  </div>
                } @else {
                  <label class="label" [attr.for]="'key-' + p.id">{{
                    'metadata.settings.key.label' | t
                  }}</label>
                  <div class="row">
                    <input
                      type="password"
                      autocomplete="new-password"
                      autocapitalize="off"
                      spellcheck="false"
                      [id]="'key-' + p.id"
                      [value]="p.apiKey"
                      [attr.aria-describedby]="'key-hint-' + p.id"
                      [attr.data-testid]="'provider-' + p.id + '-key-input'"
                      (input)="patch(p.id, { apiKey: $any($event.target).value })"
                    />
                    @if (p.apiKeySet) {
                      <button
                        type="button"
                        class="btn btn-ghost btn-sm"
                        [attr.aria-label]="
                          'metadata.settings.key.cancel.label' | t: { provider: providerName(p.id) }
                        "
                        [attr.data-testid]="'provider-' + p.id + '-key-cancel'"
                        (click)="cancelReplace(p.id)"
                      >
                        {{ 'metadata.settings.key.cancel' | t }}
                      </button>
                    }
                  </div>
                  <span class="hint" [id]="'key-hint-' + p.id">{{
                    'metadata.settings.key.hint' | t
                  }}</span>
                }
              </div>
            }
          </fieldset>
        }
      </div>

      <!-- Status -->
      <div class="stack" data-testid="provider-status">
        <div class="row" style="justify-content: space-between">
          <h3 id="provider-status-title">{{ 'metadata.settings.status.title' | t }}</h3>
          <button
            type="button"
            class="btn btn-ghost btn-sm"
            data-testid="provider-status-refresh"
            [disabled]="statusLoading()"
            (click)="loadStatus()"
          >
            {{ 'metadata.settings.status.refresh' | t }}
          </button>
        </div>
        @if (statusError(); as key) {
          <p class="hint error-text" data-testid="provider-status-error">{{ key | t }}</p>
        } @else if (statusLoading() && status().length === 0) {
          <p class="hint" data-testid="provider-status-loading">
            {{ 'metadata.settings.status.loading' | t }}
          </p>
        }
        @if (status().length > 0) {
          <div
            class="card scroll"
            role="region"
            tabindex="0"
            aria-labelledby="provider-status-title"
          >
            <table class="table" data-testid="provider-status-table">
              <caption class="sr-only">
                {{
                  'metadata.settings.status.caption' | t
                }}
              </caption>
              <thead>
                <tr>
                  <th scope="col">{{ 'metadata.settings.status.col.provider' | t }}</th>
                  <th scope="col">{{ 'metadata.settings.status.col.circuit' | t }}</th>
                  <th scope="col">{{ 'metadata.settings.status.col.lastSuccess' | t }}</th>
                  <th scope="col">{{ 'metadata.settings.status.col.lastError' | t }}</th>
                  <th scope="col" class="num">{{ 'metadata.settings.status.col.requests' | t }}</th>
                  <th scope="col" class="num">{{ 'metadata.settings.status.col.failures' | t }}</th>
                </tr>
              </thead>
              <tbody>
                @for (s of status(); track s.id) {
                  <tr [attr.data-testid]="'status-' + s.id">
                    <th scope="row">
                      {{ providerName(s.id) }}
                      @if (!s.enabled) {
                        <span class="chip">{{ 'metadata.settings.status.disabled' | t }}</span>
                      }
                    </th>
                    <td>
                      <span
                        class="status"
                        [class.status-ok]="s.circuit === 'CLOSED'"
                        [class.status-failed]="s.circuit !== 'CLOSED'"
                        [attr.data-testid]="'status-' + s.id + '-circuit'"
                        >{{ circuitKey(s) | t }}</span
                      >
                    </td>
                    <td>
                      @if (s.lastSuccessAt; as at) {
                        <time [attr.datetime]="at">{{ at | date: 'medium' }}</time>
                      } @else {
                        <span class="muted">{{ 'metadata.settings.status.never' | t }}</span>
                      }
                    </td>
                    <td>
                      @if (s.lastErrorAt; as at) {
                        <time [attr.datetime]="at">{{ at | date: 'medium' }}</time>
                        @if (s.lastError) {
                          <span class="hint">{{ s.lastError }}</span>
                        }
                      } @else {
                        <span class="muted">{{ 'metadata.settings.status.never' | t }}</span>
                      }
                    </td>
                    <td class="num">{{ s.requests24h }}</td>
                    <td class="num">{{ s.failures24h }}</td>
                  </tr>
                }
              </tbody>
            </table>
          </div>
          <span class="hint">{{ 'metadata.settings.status.hint' | t }}</span>
        }
      </div>

      <!-- Field priority -->
      <div class="stack">
        <h3 id="priority-title">{{ 'metadata.settings.priority.title' | t }}</h3>
        <p class="hint" style="margin: 0">{{ 'metadata.settings.priority.hint' | t }}</p>
        <div class="priority-grid">
          @for (group of priorityGroups; track group) {
            <div
              class="priority"
              role="group"
              [attr.aria-labelledby]="'priority-label-' + group"
              [attr.data-testid]="'priority-' + group"
            >
              <span class="label" [id]="'priority-label-' + group">{{ fieldLabel(group) }}</span>
              <ol>
                @for (id of priority()[group]; track id; let i = $index; let last = $last) {
                  <li [attr.data-testid]="'priority-' + group + '-item-' + i">
                    <span class="rank" aria-hidden="true">{{ i + 1 }}</span>
                    <span class="name">{{ providerName(id) }}</span>
                    <button
                      type="button"
                      class="move"
                      [disabled]="i === 0"
                      [attr.aria-label]="
                        'metadata.settings.priority.up'
                          | t: { provider: providerName(id), field: fieldLabel(group) }
                      "
                      [attr.data-testid]="'priority-' + group + '-' + id + '-up'"
                      (click)="move(group, i, -1)"
                    >
                      <svg
                        viewBox="0 0 16 16"
                        width="14"
                        height="14"
                        aria-hidden="true"
                        focusable="false"
                      >
                        <path d="M4 10l4-4 4 4" />
                      </svg>
                    </button>
                    <button
                      type="button"
                      class="move"
                      [disabled]="last"
                      [attr.aria-label]="
                        'metadata.settings.priority.down'
                          | t: { provider: providerName(id), field: fieldLabel(group) }
                      "
                      [attr.data-testid]="'priority-' + group + '-' + id + '-down'"
                      (click)="move(group, i, 1)"
                    >
                      <svg
                        viewBox="0 0 16 16"
                        width="14"
                        height="14"
                        aria-hidden="true"
                        focusable="false"
                      >
                        <path d="M4 6l4 4 4-4" />
                      </svg>
                    </button>
                  </li>
                }
              </ol>
            </div>
          }
        </div>
      </div>

      <!-- Behaviour -->
      <div class="field">
        <label for="metadata-threshold" class="label">{{
          'metadata.settings.threshold.label' | t
        }}</label>
        <input
          id="metadata-threshold"
          type="number"
          inputmode="numeric"
          step="1"
          data-testid="metadata-threshold"
          aria-describedby="metadata-threshold-hint"
          [min]="minThreshold"
          [max]="maxThreshold"
          [value]="threshold() ?? ''"
          [class.invalid]="thresholdInvalid()"
          [attr.aria-invalid]="thresholdInvalid() ? 'true' : null"
          (input)="setThreshold($any($event.target).value)"
        />
        <span class="hint" id="metadata-threshold-hint">{{
          'metadata.settings.threshold.hint' | t
        }}</span>
        @if (thresholdInvalid()) {
          <span class="hint error-text">{{ 'metadata.settings.threshold.invalid' | t }}</span>
        }
      </div>

      <div class="field">
        <label for="metadata-mode" class="label">{{ 'metadata.settings.mode.label' | t }}</label>
        <select
          id="metadata-mode"
          data-testid="metadata-default-mode"
          aria-describedby="metadata-mode-hint"
          (change)="mode.set($any($event.target).value)"
        >
          @for (option of modeOptions; track option.value) {
            <option [value]="option.value" [selected]="mode() === option.value">
              {{ option.key | t }}
            </option>
          }
        </select>
        <span class="hint" id="metadata-mode-hint">{{ 'metadata.settings.mode.hint' | t }}</span>
      </div>

      <div class="field">
        <label class="checkbox">
          <input
            type="checkbox"
            data-testid="metadata-auto-enrich"
            aria-describedby="metadata-auto-privacy"
            [checked]="autoEnrich()"
            (change)="autoEnrich.set($any($event.target).checked)"
          />
          <span>{{ 'metadata.settings.auto.label' | t }}</span>
        </label>
        <span class="hint" id="metadata-auto-privacy" data-testid="metadata-auto-privacy">{{
          'metadata.settings.auto.privacy' | t
        }}</span>
      </div>

      @for (message of validationErrors(); track message) {
        <p class="hint error-text" data-testid="metadata-validation">{{ message }}</p>
      }
      @if (error(); as message) {
        <p class="hint error-text" role="alert" data-testid="metadata-settings-error">
          {{ message }}
        </p>
      }

      <div class="row">
        <button
          type="submit"
          class="btn btn-primary"
          data-testid="metadata-save"
          [disabled]="busy() || !dirty() || !valid()"
        >
          {{ (busy() ? 'metadata.settings.saving' : 'metadata.settings.save') | t }}
        </button>
        @if (dirty()) {
          <button
            type="button"
            class="btn btn-ghost"
            data-testid="metadata-revert"
            (click)="revert()"
          >
            {{ 'metadata.settings.revert' | t }}
          </button>
        }
        @if (saved() && !dirty()) {
          <span class="status status-ok" data-testid="metadata-saved">{{
            'metadata.settings.saved' | t
          }}</span>
        }
      </div>
    </form>
  `,
  styles: `
    h3 {
      margin: 0;
      font-size: 14px;
    }

    .provider {
      display: flex;
      flex-direction: column;
      gap: 10px;
      margin: 0;
      padding: 12px 14px;
      border: 1px solid var(--border);
      border-radius: var(--radius);
    }

    .provider legend {
      padding: 0 6px;
      font-weight: 600;
    }

    .provider-row {
      display: flex;
      flex-wrap: wrap;
      gap: 16px;
      align-items: flex-start;
    }

    .rate {
      width: 180px;
    }

    .key .row {
      gap: 8px;
    }

    .scroll {
      overflow-x: auto;
    }

    .num {
      text-align: right;
    }

    .priority-grid {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
      gap: 12px;
    }

    .priority {
      display: flex;
      flex-direction: column;
      gap: 6px;
      padding: 10px 12px;
      border: 1px solid var(--border);
      border-radius: var(--radius);
    }

    .priority ol {
      display: flex;
      flex-direction: column;
      gap: 4px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    .priority li {
      display: flex;
      gap: 6px;
      align-items: center;
      padding: 4px 6px;
      border-radius: var(--radius);
      background: var(--surface-sunken);
    }

    .rank {
      width: 16px;
      font-size: 12px;
      color: var(--ink-muted);
    }

    .name {
      flex: 1;
    }

    .move {
      display: inline-grid;
      place-items: center;
      width: 28px;
      height: 28px;
      padding: 0;
      border: 1px solid var(--border-strong);
      border-radius: var(--radius);
      background: var(--surface);
      color: var(--ink);
      cursor: pointer;
    }

    .move svg {
      fill: none;
      stroke: currentcolor;
      stroke-width: 1.6;
      stroke-linecap: round;
      stroke-linejoin: round;
    }

    .move:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }

    input.invalid {
      border-color: var(--danger);
    }

    .error-text {
      color: var(--danger);
    }
  `,
})
export class SettingsMetadataComponent {
  private readonly settingsApi = inject(SettingsService);
  private readonly providersApi = inject(ProvidersService);
  private readonly i18n = inject(I18nService);
  private readonly injector = inject(Injector);

  /** The `metadata` block as last stored. */
  readonly settings = input.required<MetadataSettings>();
  /** Emits the full settings resource after a successful save. */
  readonly settingsSaved = output<AppSettings>();

  readonly minRate = MIN_RATE;
  readonly maxRate = MAX_RATE;
  readonly minThreshold = MIN_THRESHOLD;
  readonly maxThreshold = MAX_THRESHOLD;
  readonly modeOptions = MODE_OPTIONS;
  readonly priorityGroups = PRIORITY_GROUPS;

  readonly drafts = signal<ProviderDraft[]>([]);
  readonly priority = signal<FieldPriority>(emptyPriority());
  readonly threshold = signal<number | null>(80);
  readonly mode = signal<ReplaceMode>('FILL_GAPS');
  readonly autoEnrich = signal(false);

  readonly busy = signal(false);
  readonly saved = signal(false);
  readonly error = signal<string | null>(null);
  readonly live = signal('');
  private filledFrom = '';

  readonly status = signal<ProviderHealth[]>([]);
  readonly statusLoading = signal(false);
  /** Catalog key of the inline status failure message, or null. */
  readonly statusError = signal<string | null>(null);

  readonly thresholdInvalid = computed(() => {
    const value = this.threshold();
    return (
      value === null || !Number.isInteger(value) || value < MIN_THRESHOLD || value > MAX_THRESHOLD
    );
  });

  readonly validationErrors = computed(() =>
    this.drafts()
      .filter((p) => this.rateInvalid(p))
      .map((p) =>
        this.i18n.t('metadata.settings.provider.rate.invalid', {
          provider: this.providerName(p.id),
        }),
      ),
  );

  readonly valid = computed(
    () => !this.thresholdInvalid() && this.drafts().every((p) => !this.rateInvalid(p)),
  );

  /** What a Save would send, or null when nothing changed. */
  readonly payload = computed<MetadataSettingsUpdate | null>(() => {
    const stored = this.settings();
    const body: MetadataSettingsUpdate = {};

    const providers: MetadataProviderUpdate[] = [];
    for (const draft of this.drafts()) {
      const base = stored.providers.find((p) => p.id === draft.id);
      if (!base) continue;
      const entry: MetadataProviderUpdate = { id: draft.id };
      if (draft.enabled !== base.enabled) entry.enabled = draft.enabled;
      if (draft.rate !== null && draft.rate !== base.rateLimitPerSec) {
        entry.rateLimitPerSec = draft.rate;
      }
      const key = this.keyToSend(draft);
      if (key !== undefined) entry.apiKey = key;
      if (Object.keys(entry).length > 1) providers.push(entry);
    }
    if (providers.length > 0) body.providers = providers;

    const current = this.priority();
    if (PRIORITY_GROUPS.some((g) => !sameList(current[g], stored.fieldPriority[g]))) {
      body.fieldPriority = { ...current };
    }

    const threshold = this.threshold();
    if (threshold !== null && threshold !== stored.autoApplyThreshold) {
      body.autoApplyThreshold = threshold;
    }
    if (this.mode() !== stored.defaultReplaceMode) body.defaultReplaceMode = this.mode();
    if (this.autoEnrich() !== stored.autoEnrichNewBooks) {
      body.autoEnrichNewBooks = this.autoEnrich();
    }
    return Object.keys(body).length > 0 ? body : null;
  });

  readonly dirty = computed(() => this.payload() !== null);

  constructor() {
    effect(() => {
      const stored = this.settings();
      // A re-emitted identical block (the page refreshing after its own form saved) must not wipe edits.
      if (JSON.stringify(stored) !== this.filledFrom) this.fill(stored);
    });
    this.loadStatus();
  }

  providerName(id: string): string {
    const key = PROVIDER_NAME_KEYS[id];
    return key ? this.i18n.t(key) : id;
  }

  fieldLabel(group: MetadataGroup): string {
    return this.i18n.t(FIELD_LABEL_KEYS[group]);
  }

  circuitKey(health: ProviderHealth): string {
    return CIRCUIT_KEYS[health.circuit] ?? CIRCUIT_KEYS.OPEN;
  }

  supportsKey(id: string): boolean {
    return KEY_PROVIDERS.includes(id);
  }

  rateInvalid(draft: ProviderDraft): boolean {
    return draft.rate === null || draft.rate < MIN_RATE || draft.rate > MAX_RATE;
  }

  patch(id: string, change: Partial<ProviderDraft>): void {
    this.saved.set(false);
    this.drafts.update((list) => list.map((p) => (p.id === id ? { ...p, ...change } : p)));
  }

  setRate(id: string, raw: string): void {
    const parsed = raw.trim() === '' ? null : Number(raw);
    this.patch(id, { rate: parsed === null || Number.isNaN(parsed) ? null : parsed });
  }

  setThreshold(raw: string): void {
    const parsed = raw.trim() === '' ? null : Number(raw);
    this.saved.set(false);
    this.threshold.set(parsed === null || Number.isNaN(parsed) ? null : parsed);
  }

  /** Switches a key row between its states and moves focus to the control that replaces the pressed one. */
  setKeyMode(id: string, keyMode: KeyMode, focusTestId: string): void {
    this.patch(id, { keyMode, apiKey: '' });
    this.focus(focusTestId);
  }

  cancelReplace(id: string): void {
    this.patch(id, { keyMode: 'keep', apiKey: '' });
    this.focus(`provider-${id}-key-replace`);
  }

  /** Moves `group`'s item at `index` by `delta` (-1 up, +1 down) and announces the new position. */
  move(group: MetadataGroup, index: number, delta: -1 | 1): void {
    const list = [...this.priority()[group]];
    const target = index + delta;
    if (target < 0 || target >= list.length) return;
    const [item] = list.splice(index, 1);
    list.splice(target, 0, item);
    this.saved.set(false);
    this.priority.update((all) => ({ ...all, [group]: list }));
    this.live.set(
      this.i18n.t('metadata.settings.priority.moved', {
        provider: this.providerName(item),
        position: target + 1,
        total: list.length,
        field: this.fieldLabel(group),
      }),
    );

    // The pressed button follows the item; at an end it is now disabled, so fall back to its sibling.
    const same = delta < 0 ? 'up' : 'down';
    const other = delta < 0 ? 'down' : 'up';
    const atEnd = delta < 0 ? target === 0 : target === list.length - 1;
    this.focus(`priority-${group}-${item}-${atEnd ? other : same}`);
  }

  revert(): void {
    this.fill(this.settings());
    this.saved.set(false);
    this.error.set(null);
  }

  save(event?: Event): void {
    event?.preventDefault();
    const body = this.payload();
    if (!body || this.busy() || !this.valid()) return;

    this.busy.set(true);
    this.error.set(null);
    this.saved.set(false);

    this.settingsApi.update({ metadata: body }).subscribe({
      next: (updated) => {
        this.busy.set(false);
        if (updated.metadata) this.fill(updated.metadata);
        this.saved.set(true);
        this.live.set(this.i18n.t('metadata.settings.saved'));
        this.settingsSaved.emit(updated);
        this.loadStatus();
      },
      error: (error: ApiError) => {
        this.busy.set(false);
        const message = this.i18n.t('metadata.settings.error', { message: error.message });
        this.error.set(message);
        this.live.set(message);
      },
    });
  }

  loadStatus(): void {
    this.statusLoading.set(true);
    this.statusError.set(null);
    this.providersApi.status().subscribe({
      next: (list) => {
        this.statusLoading.set(false);
        this.status.set(list);
      },
      error: (error: ApiError) => {
        this.statusLoading.set(false);
        this.statusError.set(
          error.status === 403
            ? 'metadata.settings.status.forbidden'
            : 'metadata.settings.status.unavailable',
        );
      },
    });
  }

  /** `""` clears, a non-empty string sets, undefined leaves the stored key alone. */
  private keyToSend(draft: ProviderDraft): string | undefined {
    if (!this.supportsKey(draft.id)) return undefined;
    if (draft.keyMode === 'clear') return '';
    const typed = draft.apiKey.trim();
    return typed === '' ? undefined : typed;
  }

  private fill(from: MetadataSettings): void {
    this.filledFrom = JSON.stringify(from);
    this.drafts.set(
      from.providers.map((p) => ({
        id: p.id,
        enabled: p.enabled,
        rate: p.rateLimitPerSec,
        apiKeySet: p.apiKeySet,
        keyMode: 'keep',
        apiKey: '',
      })),
    );
    this.priority.set(structuredClone(from.fieldPriority));
    this.threshold.set(from.autoApplyThreshold);
    this.mode.set(from.defaultReplaceMode);
    this.autoEnrich.set(from.autoEnrichNewBooks);
  }

  private focus(testId: string): void {
    afterNextRender(
      () => {
        const el = document.querySelector<HTMLElement>(`[data-testid="${testId}"]`);
        el?.focus();
      },
      { injector: this.injector },
    );
  }
}

function emptyPriority(): FieldPriority {
  return Object.fromEntries(METADATA_GROUPS.map((g) => [g, [] as string[]])) as FieldPriority;
}

function sameList(a: readonly string[] | undefined, b: readonly string[] | undefined): boolean {
  const x = a ?? [];
  const y = b ?? [];
  return x.length === y.length && x.every((v, i) => v === y[i]);
}
