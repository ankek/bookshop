import {
  ChangeDetectionStrategy,
  Component,
  ElementRef,
  Injector,
  afterNextRender,
  computed,
  inject,
  input,
  model,
  output,
  signal,
  viewChild,
} from '@angular/core';

import {
  BULK_EDIT_LIMIT,
  BULK_LIST_GROUPS,
  BulkEditRequest,
  BulkListGroup,
  METADATA_GROUPS,
  MetadataGroup,
  lockKey,
} from '../../core/api/metadata.types';
import { AuthService } from '../../core/auth/auth.service';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { MetadataError, MetadataService } from '../../core/services/metadata.service';

type SetKey =
  'subtitle' | 'description' | 'publisher' | 'publishedDate' | 'seriesName' | 'language';
type LockChoice = 'leave' | 'lock' | 'unlock';

interface SetField {
  key: SetKey;
  label: string;
  multiline?: boolean;
  placeholder?: string;
}

/** Fields offered as "set"; a group is either set or add/remove, never both (A91). */
const SET_FIELDS: readonly SetField[] = [
  { key: 'publisher', label: 'metadata.field.publisher' },
  {
    key: 'publishedDate',
    label: 'metadata.field.publishedDate',
    placeholder: 'metadata.edit.placeholder.date',
  },
  { key: 'language', label: 'metadata.field.language' },
  { key: 'seriesName', label: 'metadata.field.seriesName' },
  { key: 'subtitle', label: 'metadata.field.subtitle' },
  { key: 'description', label: 'metadata.field.description', multiline: true },
];

const LIST_FIELDS: readonly { group: BulkListGroup; label: string }[] = [
  { group: 'authors', label: 'metadata.field.authors' },
  { group: 'categories', label: 'metadata.field.categories' },
  { group: 'tags', label: 'metadata.field.tags' },
];

const ERROR_KEYS: Record<string, string> = {
  BULK_LIMIT_EXCEEDED: 'metadata.bulk.error.BULK_LIMIT_EXCEEDED',
  BOOK_NOT_FOUND: 'metadata.bulk.error.BOOK_NOT_FOUND',
  VALIDATION_FAILED: 'metadata.bulk.error.VALIDATION_FAILED',
  FORBIDDEN: 'metadata.bulk.error.FORBIDDEN',
};

const FOCUSABLE =
  'button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [href], [tabindex]:not([tabindex="-1"])';

const norm = (value: string) => value.trim().toLowerCase();

/**
 * Chip input: Enter or comma adds the typed value, blur adds it too (so a
 * pending value is never lost when the user tabs to Review), Backspace on an
 * empty field removes the last chip. Chip buttons are named by their sr-only
 * text; the visible cross is decorative.
 */
@Component({
  selector: 'app-chip-input',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    <div class="chips">
      @for (value of values(); track value) {
        <span class="chip chip-accent">
          {{ value }}
          <button
            type="button"
            class="chip-x"
            [attr.data-testid]="testid() + '-remove-' + value"
            (click)="remove(value)"
          >
            <span aria-hidden="true">✕</span>
            <span class="sr-only">{{ 'metadata.bulk.chipRemove' | t: { value: value } }}</span>
          </button>
        </span>
      }
      <input
        type="text"
        class="chip-field"
        autocomplete="off"
        [attr.data-testid]="testid()"
        [attr.aria-label]="label()"
        [value]="draft()"
        (input)="draft.set($any($event.target).value)"
        (keydown)="onKey($event)"
        (blur)="commit()"
      />
    </div>
  `,
  styles: `
    :host {
      display: block;
    }

    .chips {
      display: flex;
      flex-wrap: wrap;
      gap: 6px;
      align-items: center;
      padding: 4px 6px;
      border: 1px solid var(--border-strong);
      border-radius: var(--radius);
      background: var(--surface);
    }

    .chip-field {
      flex: 1;
      min-width: 120px;
      border: 0;
      background: transparent;
    }

    .chip-field:focus-visible {
      outline: 2px solid var(--accent);
    }

    .chip-x {
      padding: 0 2px;
      border: 0;
      background: transparent;
      color: inherit;
      cursor: pointer;
    }

    .chip-x:focus-visible {
      outline: 2px solid var(--accent);
    }
  `,
})
export class ChipInput {
  readonly values = model<string[]>([]);
  readonly label = input.required<string>();
  readonly testid = input.required<string>();

  protected readonly draft = signal('');

  protected onKey(event: KeyboardEvent): void {
    if (event.key === 'Enter' || event.key === ',') {
      event.preventDefault();
      event.stopPropagation();
      this.commit();
    } else if (event.key === 'Backspace' && this.draft() === '' && this.values().length > 0) {
      this.values.set(this.values().slice(0, -1));
    }
  }

  protected commit(): void {
    const value = this.draft().trim();
    this.draft.set('');
    if (!value) return;
    if (this.values().some((v) => norm(v) === norm(value))) return;
    this.values.set([...this.values(), value]);
  }

  protected remove(value: string): void {
    this.values.set(this.values().filter((v) => v !== value));
  }
}

/**
 * Bulk edit dialog (surface 5, pattern 3). Header "Edit N books"; "set" fields
 * each have an Apply checkbox, list fields take Add / Remove chips, locks are
 * leave / lock / unlock per group. Review leads to a confirm step that
 * restates the count; the server call is all or nothing (A29).
 *
 * Needs `CAN_BULK_EDIT`; nothing renders without it. Modal: Tab trapped,
 * Escape steps back or closes, focus returns to the opener.
 */
@Component({
  selector: 'app-bulk-edit-dialog',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe, ChipInput],
  template: `
    @if (allowed() && isOpen()) {
      <div class="scrim" (click)="onScrim($event)">
        <div
          #dialog
          class="card card-pad stack dialog"
          role="dialog"
          aria-modal="true"
          aria-labelledby="bulk-title"
          data-testid="bulk-dialog"
          (keydown)="onKeydown($event)"
        >
          <h2 id="bulk-title" data-testid="bulk-title">
            {{ 'metadata.bulk.title' | t: { n: count() } }}
          </h2>

          @if (tooMany()) {
            <div class="banner banner-danger" role="alert" data-testid="bulk-limit">
              {{ 'metadata.bulk.tooMany' | t: { limit: limit } }}
            </div>
          }

          @if (step() === 'form') {
            <p class="muted">{{ 'metadata.bulk.intro' | t }}</p>

            <fieldset class="stack fieldset">
              <legend>{{ 'metadata.bulk.setHeading' | t }}</legend>
              <p class="muted small">{{ 'metadata.bulk.setHint' | t }}</p>
              @for (f of setFields; track f.key) {
                <div class="setrow">
                  <label class="choice">
                    <input
                      type="checkbox"
                      [attr.data-testid]="'bulk-apply-' + f.key"
                      [checked]="applied()[f.key]"
                      (change)="setApplied(f.key, $any($event.target).checked)"
                    />
                    <span>{{ 'metadata.bulk.apply' | t }}</span>
                  </label>
                  <div class="field">
                    <label [for]="'bulk-value-' + f.key">{{ f.label | t }}</label>
                    @if (f.multiline) {
                      <textarea
                        [id]="'bulk-value-' + f.key"
                        rows="3"
                        [attr.data-testid]="'bulk-value-' + f.key"
                        [value]="values()[f.key]"
                        (input)="setValue(f.key, $any($event.target).value)"
                      ></textarea>
                    } @else {
                      <input
                        type="text"
                        [id]="'bulk-value-' + f.key"
                        [attr.data-testid]="'bulk-value-' + f.key"
                        [attr.placeholder]="f.placeholder ? (f.placeholder | t) : null"
                        [value]="values()[f.key]"
                        (input)="setValue(f.key, $any($event.target).value)"
                      />
                    }
                  </div>
                </div>
              }
            </fieldset>

            <fieldset class="stack fieldset">
              <legend>{{ 'metadata.bulk.listHeading' | t }}</legend>
              <p class="muted small">{{ 'metadata.bulk.chipHint' | t }}</p>
              @for (f of listFields; track f.group) {
                <div class="listrow">
                  <strong>{{ f.label | t }}</strong>
                  <div class="field">
                    <span class="label">{{ 'metadata.bulk.add' | t }}</span>
                    <app-chip-input
                      [testid]="'bulk-add-' + f.group"
                      [label]="'metadata.bulk.addAria' | t: { field: (f.label | t) }"
                      [values]="adds()[f.group]"
                      (valuesChange)="setList('add', f.group, $event)"
                    />
                  </div>
                  <div class="field">
                    <span class="label">{{ 'metadata.bulk.remove' | t }}</span>
                    <app-chip-input
                      [testid]="'bulk-remove-' + f.group"
                      [label]="'metadata.bulk.removeAria' | t: { field: (f.label | t) }"
                      [values]="removes()[f.group]"
                      (valuesChange)="setList('remove', f.group, $event)"
                    />
                  </div>
                </div>
              }
              @for (c of conflicts(); track c.group + c.value) {
                <p class="error" role="alert" data-testid="bulk-conflict">
                  {{ 'metadata.bulk.conflict' | t: { value: c.value, field: (c.label | t) } }}
                </p>
              }
            </fieldset>

            <fieldset class="stack fieldset">
              <legend>{{ 'metadata.bulk.lockHeading' | t }}</legend>
              <div class="locks">
                @for (g of groups; track g) {
                  <div class="field">
                    <label [for]="'bulk-lock-' + g">{{ 'metadata.field.' + g | t }}</label>
                    <select
                      [id]="'bulk-lock-' + g"
                      [attr.data-testid]="'bulk-lock-' + g"
                      [value]="locks()[g]"
                      (change)="setLock(g, $any($event.target).value)"
                    >
                      <option value="leave">{{ 'metadata.bulk.lock.leave' | t }}</option>
                      <option value="lock">{{ 'metadata.bulk.lock.lock' | t }}</option>
                      <option value="unlock">{{ 'metadata.bulk.lock.unlock' | t }}</option>
                    </select>
                  </div>
                }
              </div>
            </fieldset>
          } @else {
            <div class="banner banner-warning stack" role="alert" data-testid="bulk-confirm-text">
              <strong>{{ 'metadata.bulk.confirm.title' | t }}</strong>
              <span data-testid="bulk-confirm-count">{{
                'metadata.bulk.confirm.count' | t: { n: count() }
              }}</span>
              <span>{{ 'metadata.bulk.confirm.fields' | t: { fields: changedFieldsText() } }}</span>
            </div>
          }

          @if (nothingChosen() && step() === 'form' && attempted()) {
            <p class="error" role="alert" data-testid="bulk-nothing">
              {{ 'metadata.bulk.nothing' | t }}
            </p>
          }

          <div
            class="banner banner-danger"
            role="alert"
            data-testid="bulk-error"
            [hidden]="!error()"
          >
            {{ error() }}
          </div>

          <div class="row" style="justify-content: flex-end">
            @if (step() === 'confirm') {
              <button
                type="button"
                class="btn btn-ghost"
                data-testid="bulk-back"
                [disabled]="saving()"
                (click)="step.set('form')"
              >
                {{ 'metadata.bulk.confirm.back' | t }}
              </button>
              <button
                type="button"
                class="btn btn-primary"
                data-testid="bulk-confirm"
                [disabled]="saving() || tooMany()"
                (click)="save()"
              >
                {{
                  saving()
                    ? ('metadata.bulk.saving' | t)
                    : ('metadata.bulk.confirm.yes' | t: { n: count() })
                }}
              </button>
            } @else {
              <button
                type="button"
                class="btn btn-ghost"
                data-testid="bulk-cancel"
                (click)="close()"
              >
                {{ 'metadata.bulk.cancel' | t }}
              </button>
              <button
                type="button"
                class="btn btn-primary"
                data-testid="bulk-review"
                [disabled]="tooMany() || conflicts().length > 0"
                (click)="review()"
              >
                {{ 'metadata.bulk.review' | t }}
              </button>
            }
          </div>
        </div>
      </div>
    }
  `,
  styles: `
    :host {
      display: contents;
    }

    .scrim {
      display: grid;
      position: fixed;
      z-index: 20;
      background: rgb(0 0 0 / 45%);
      inset: 0;
      padding: 24px;
      place-items: center;
    }

    .dialog {
      width: 100%;
      max-width: 640px;
      max-height: 100%;
      overflow: auto;
    }

    .fieldset {
      margin: 0;
      padding: 0;
      border: 0;
    }

    .fieldset legend {
      font-weight: 600;
    }

    .choice {
      display: flex;
      gap: 8px;
      align-items: center;
      cursor: pointer;
      white-space: nowrap;
    }

    .setrow {
      display: grid;
      grid-template-columns: 110px 1fr;
      gap: 12px;
      align-items: end;
    }

    .listrow {
      display: grid;
      gap: 6px;
    }

    .locks {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(180px, 1fr));
      gap: 10px;
    }

    .small {
      margin: 0;
      font-size: 13px;
    }

    .error {
      margin: 0;
      color: var(--danger);
    }
  `,
})
export class BulkEditDialog {
  /** The selected books. */
  readonly bookIds = input<readonly number[]>([]);

  /** Server accepted the edit; carries the `updated` count. */
  readonly saved = output<number>();
  readonly closed = output<void>();

  private readonly auth = inject(AuthService);
  private readonly service = inject(MetadataService);
  private readonly i18n = inject(I18nService);
  private readonly injector = inject(Injector);
  private readonly dialog = viewChild<ElementRef<HTMLElement>>('dialog');

  private opener: HTMLElement | null = null;

  protected readonly limit = BULK_EDIT_LIMIT;
  protected readonly setFields = SET_FIELDS;
  protected readonly listFields = LIST_FIELDS;
  protected readonly groups: readonly MetadataGroup[] = METADATA_GROUPS;

  readonly allowed = computed(() => this.auth.can('CAN_BULK_EDIT'));
  readonly isOpen = signal(false);
  readonly step = signal<'form' | 'confirm'>('form');
  readonly saving = signal(false);
  readonly error = signal<string | null>(null);
  readonly attempted = signal(false);

  readonly applied = signal<Record<SetKey, boolean>>(emptyFlags());
  readonly values = signal<Record<SetKey, string>>(emptyValues());
  readonly adds = signal<Record<BulkListGroup, string[]>>(emptyLists());
  readonly removes = signal<Record<BulkListGroup, string[]>>(emptyLists());
  readonly locks = signal<Record<MetadataGroup, LockChoice>>(emptyLocks());

  readonly count = computed(() => this.bookIds().length);
  readonly tooMany = computed(() => this.count() > BULK_EDIT_LIMIT);

  /** Same value (case-insensitive, trimmed) in Add and Remove is a 400 on the server (A91). */
  readonly conflicts = computed(() => {
    const out: { group: BulkListGroup; label: string; value: string }[] = [];
    for (const f of LIST_FIELDS) {
      const removed = new Set(this.removes()[f.group].map(norm));
      for (const value of this.adds()[f.group]) {
        if (removed.has(norm(value))) out.push({ group: f.group, label: f.label, value });
      }
    }
    return out;
  });

  /** The request body for the current form, or null when nothing was chosen. */
  readonly request = computed<BulkEditRequest | null>(() => {
    const body: BulkEditRequest = { bookIds: [...this.bookIds()] };
    const set: NonNullable<BulkEditRequest['set']> = {};
    for (const f of SET_FIELDS) {
      if (!this.applied()[f.key]) continue;
      const text = this.values()[f.key].trim();
      set[f.key] = text === '' ? null : text;
    }
    const add: NonNullable<BulkEditRequest['add']> = {};
    const remove: NonNullable<BulkEditRequest['remove']> = {};
    for (const group of BULK_LIST_GROUPS) {
      if (this.adds()[group].length > 0) add[group] = [...this.adds()[group]];
      if (this.removes()[group].length > 0) remove[group] = [...this.removes()[group]];
    }
    const locks: NonNullable<BulkEditRequest['locks']> = {};
    for (const group of METADATA_GROUPS) {
      const choice = this.locks()[group];
      if (choice !== 'leave') locks[lockKey(group)] = choice === 'lock';
    }
    if (Object.keys(set).length > 0) body.set = set;
    if (Object.keys(add).length > 0) body.add = add;
    if (Object.keys(remove).length > 0) body.remove = remove;
    if (Object.keys(locks).length > 0) body.locks = locks;
    return body.set || body.add || body.remove || body.locks ? body : null;
  });

  readonly nothingChosen = computed(() => this.request() === null);

  readonly changedFieldsText = computed(() => {
    const body = this.request();
    if (!body) return '';
    const labels = new Set<string>();
    for (const key of Object.keys(body.set ?? {})) labels.add(this.fieldLabel(key));
    for (const key of [...Object.keys(body.add ?? {}), ...Object.keys(body.remove ?? {})]) {
      labels.add(this.fieldLabel(key));
    }
    for (const key of Object.keys(body.locks ?? {})) {
      labels.add(
        `${this.fieldLabel(key.slice(0, -'Locked'.length))} (${this.i18n.t('metadata.bulk.lockHeading').toLowerCase()})`,
      );
    }
    return [...labels].join(', ');
  });

  private fieldLabel(key: string): string {
    return this.i18n.t(`metadata.field.${key}`);
  }

  /** Opens the dialog; no-op without `CAN_BULK_EDIT`. */
  open(): void {
    if (!this.allowed()) return;
    this.opener = document.activeElement as HTMLElement | null;
    this.applied.set(emptyFlags());
    this.values.set(emptyValues());
    this.adds.set(emptyLists());
    this.removes.set(emptyLists());
    this.locks.set(emptyLocks());
    this.step.set('form');
    this.saving.set(false);
    this.error.set(null);
    this.attempted.set(false);
    this.isOpen.set(true);
    this.focusAfterRender(() => this.focusables()[0]);
  }

  close(): void {
    if (!this.isOpen()) return;
    this.isOpen.set(false);
    this.closed.emit();
    const opener = this.opener;
    this.focusAfterRender(() => (opener?.isConnected ? opener : null));
  }

  setApplied(key: SetKey, on: boolean): void {
    this.applied.update((a) => ({ ...a, [key]: on }));
  }

  /** Typing into a value ticks its Apply box, so a value is never silently ignored. */
  setValue(key: SetKey, value: string): void {
    this.values.update((v) => ({ ...v, [key]: value }));
    if (value !== '' && !this.applied()[key]) this.setApplied(key, true);
  }

  setList(kind: 'add' | 'remove', group: BulkListGroup, list: string[]): void {
    const state = kind === 'add' ? this.adds : this.removes;
    state.update((s) => ({ ...s, [group]: list }));
  }

  setLock(group: MetadataGroup, choice: LockChoice): void {
    this.locks.update((l) => ({ ...l, [group]: choice }));
  }

  review(): void {
    this.attempted.set(true);
    if (this.nothingChosen() || this.tooMany() || this.conflicts().length > 0) return;
    this.error.set(null);
    this.step.set('confirm');
    this.focusAfterRender(() =>
      this.dialog()?.nativeElement.querySelector<HTMLElement>('[data-testid="bulk-confirm"]'),
    );
  }

  save(): void {
    const body = this.request();
    if (!body || this.saving() || this.tooMany()) return;
    this.saving.set(true);
    this.error.set(null);
    this.service.bulkEdit(body).subscribe({
      next: (result) => {
        this.saving.set(false);
        this.saved.emit(result.updated);
        this.close();
      },
      error: (error: unknown) => {
        this.saving.set(false);
        this.step.set('form');
        this.error.set(this.messageFor(error));
      },
    });
  }

  private messageFor(error: unknown): string {
    const code = (error as { code?: string } | null)?.code ?? '';
    const base = this.i18n.t(ERROR_KEYS[code] ?? 'metadata.bulk.error.generic');
    if (error instanceof MetadataError && error.isValidation && error.generalErrors.length > 0) {
      return `${base} ${error.generalErrors.join(' ')}`;
    }
    return base;
  }

  onKeydown(event: KeyboardEvent): void {
    if (event.key === 'Escape') {
      event.preventDefault();
      event.stopPropagation();
      if (this.step() === 'confirm' && !this.saving()) this.step.set('form');
      else if (!this.saving()) this.close();
    } else if (event.key === 'Tab') {
      this.trapTab(event);
    }
  }

  onScrim(event: MouseEvent): void {
    if (event.target === event.currentTarget && !this.saving()) this.close();
  }

  private focusables(): HTMLElement[] {
    const root = this.dialog()?.nativeElement;
    if (!root) return [];
    return [...root.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
      (el) => !el.hidden && el.getAttribute('tabindex') !== '-1',
    );
  }

  private trapTab(event: KeyboardEvent): void {
    const root = this.dialog()?.nativeElement;
    const items = this.focusables();
    if (!root || items.length === 0) return;
    const first = items[0];
    const last = items[items.length - 1];
    const active = document.activeElement;
    if (event.shiftKey && (active === first || !root.contains(active))) {
      event.preventDefault();
      last.focus();
    } else if (!event.shiftKey && (active === last || !root.contains(active))) {
      event.preventDefault();
      first.focus();
    }
  }

  private focusAfterRender(find: () => HTMLElement | null | undefined): void {
    afterNextRender(() => find()?.focus(), { injector: this.injector });
  }
}

function emptyFlags(): Record<SetKey, boolean> {
  return Object.fromEntries(SET_FIELDS.map((f) => [f.key, false])) as Record<SetKey, boolean>;
}

function emptyValues(): Record<SetKey, string> {
  return Object.fromEntries(SET_FIELDS.map((f) => [f.key, ''])) as Record<SetKey, string>;
}

function emptyLists(): Record<BulkListGroup, string[]> {
  return { authors: [], categories: [], tags: [] };
}

function emptyLocks(): Record<MetadataGroup, LockChoice> {
  return Object.fromEntries(METADATA_GROUPS.map((g) => [g, 'leave'])) as Record<
    MetadataGroup,
    LockChoice
  >;
}
