import {
  ChangeDetectionStrategy,
  Component,
  ElementRef,
  Injector,
  afterNextRender,
  computed,
  effect,
  inject,
  input,
  output,
  signal,
  untracked,
} from '@angular/core';

import {
  METADATA_VALUE_GROUP,
  MetadataGroup,
  MetadataUpdateRequest,
  MetadataValueKey,
  lockKey,
} from '../../core/api/metadata.types';
import { Book } from '../../core/api/types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { MetadataError, MetadataService } from '../../core/services/metadata.service';
import { ErrorBanner } from '../../shared/components/error-banner';
import { LockToggle } from './lock-toggle.component';
import { ProvenanceBadge } from './provenance-badge.component';

type Kind = 'text' | 'area' | 'list' | 'number';
type Draft = Record<MetadataValueKey, string>;
type Locks = Record<EditGroup, boolean>;
type EditGroup = Exclude<MetadataGroup, 'cover'>;

interface FieldDef {
  key: MetadataValueKey;
  kind: Kind;
  /** Literal i18n key (the catalog-coverage spec scans for literals). */
  label: string;
  placeholder?: string;
}

interface GroupDef {
  group: EditGroup;
  fields: FieldDef[];
}

interface SectionDef {
  id: string;
  title: string;
  groups: GroupDef[];
}

const SECTIONS: SectionDef[] = [
  {
    id: 'identity',
    title: 'metadata.section.identity',
    groups: [
      { group: 'title', fields: [{ key: 'title', kind: 'text', label: 'metadata.field.title' }] },
      {
        group: 'subtitle',
        fields: [{ key: 'subtitle', kind: 'text', label: 'metadata.field.subtitle' }],
      },
      {
        group: 'authors',
        fields: [{ key: 'authors', kind: 'list', label: 'metadata.field.authors' }],
      },
    ],
  },
  {
    id: 'publication',
    title: 'metadata.section.publication',
    groups: [
      {
        group: 'publisher',
        fields: [{ key: 'publisher', kind: 'text', label: 'metadata.field.publisher' }],
      },
      {
        group: 'publishedDate',
        fields: [
          {
            key: 'publishedDate',
            kind: 'text',
            label: 'metadata.field.publishedDate',
            placeholder: 'metadata.edit.placeholder.date',
          },
        ],
      },
      {
        group: 'language',
        fields: [{ key: 'language', kind: 'text', label: 'metadata.field.language' }],
      },
      {
        group: 'isbn',
        fields: [
          { key: 'isbn10', kind: 'text', label: 'metadata.field.isbn10' },
          { key: 'isbn13', kind: 'text', label: 'metadata.field.isbn13' },
        ],
      },
      {
        group: 'pageCount',
        fields: [{ key: 'pageCount', kind: 'number', label: 'metadata.field.pageCount' }],
      },
    ],
  },
  {
    id: 'content',
    title: 'metadata.section.content',
    groups: [
      {
        group: 'description',
        fields: [{ key: 'description', kind: 'area', label: 'metadata.field.description' }],
      },
      {
        group: 'categories',
        fields: [{ key: 'categories', kind: 'list', label: 'metadata.field.categories' }],
      },
      { group: 'tags', fields: [{ key: 'tags', kind: 'list', label: 'metadata.field.tags' }] },
    ],
  },
  {
    id: 'series',
    title: 'metadata.section.series',
    groups: [
      {
        group: 'series',
        fields: [
          { key: 'seriesName', kind: 'text', label: 'metadata.field.seriesName' },
          { key: 'seriesNumber', kind: 'number', label: 'metadata.field.seriesNumber' },
          { key: 'seriesTotal', kind: 'number', label: 'metadata.field.seriesTotal' },
        ],
      },
    ],
  },
];

const FIELDS: FieldDef[] = SECTIONS.flatMap((s) => s.groups.flatMap((g) => g.fields));
const KIND_OF = Object.fromEntries(FIELDS.map((f) => [f.key, f.kind])) as Record<
  MetadataValueKey,
  Kind
>;
const EDIT_GROUPS: EditGroup[] = SECTIONS.flatMap((s) => s.groups.map((g) => g.group));

type Normalized = string | number | string[] | null;

function normalize(key: MetadataValueKey, raw: string): Normalized {
  switch (KIND_OF[key]) {
    case 'list': {
      const items = raw
        .split(/\r?\n/)
        .map((s) => s.trim())
        .filter(Boolean);
      return items.length ? items : null;
    }
    case 'number': {
      const text = raw.trim();
      return text === '' ? null : Number(text);
    }
    default: {
      const text = raw.trim();
      // title is not nullable: an empty title stays "" so it can be rejected.
      return text === '' && key !== 'title' ? null : text;
    }
  }
}

function toDraft(book: Book): Draft {
  const m = book.metadata;
  const draft = {} as Draft;
  for (const { key, kind } of FIELDS) {
    const value = m[key] as string | number | string[] | null;
    draft[key] = Array.isArray(value) ? value.join('\n') : value == null ? '' : String(value);
    if (kind === 'number' && value == null) draft[key] = '';
  }
  return draft;
}

function toLocks(book: Book): Locks {
  const out = {} as Locks;
  for (const g of EDIT_GROUPS) out[g] = book.metadata[lockKey(g)];
  return out;
}

function emptyDraft(): Draft {
  return Object.fromEntries(FIELDS.map((f) => [f.key, ''])) as Draft;
}

function emptyLocks(): Locks {
  return Object.fromEntries(EDIT_GROUPS.map((g) => [g, false])) as Locks;
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

/**
 * Edit mode for a book's metadata (contracts/ui-surfaces.md, surface 1).
 *
 * Grouped sections; each row has a lock toggle and a provenance badge. Save
 * sends a minimal partial PUT (changed keys plus lock changes only); server
 * validation `details` land under the field they name. `Esc` cancels, asking
 * first only when there are unsaved changes. When the `book` input changes
 * while editing (a `book-update` push), fields the user has not touched adopt
 * the new values and touched ones keep the draft.
 */
@Component({
  selector: 'app-metadata-edit',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe, LockToggle, ProvenanceBadge, ErrorBanner],
  template: `
    <form
      class="edit stack"
      role="group"
      aria-labelledby="me-heading"
      novalidate
      (submit)="$event.preventDefault(); save()"
      (keydown.escape)="onEscape($event)"
      (keydown.control.enter)="save()"
      (keydown.meta.enter)="save()"
    >
      <h2 id="me-heading" class="heading">{{ 'metadata.edit.title' | t }}</h2>

      @if (generalError(); as error) {
        <app-error-banner [error]="error" />
      }
      @if (summary(); as text) {
        <div class="banner banner-error" role="alert" data-testid="edit-summary">
          <p>{{ text }}</p>
          @for (line of generalMessages(); track line) {
            <p>{{ line }}</p>
          }
        </div>
      }

      @for (section of sections; track section.id) {
        <section class="stack section" [attr.aria-labelledby]="'me-sec-' + section.id">
          <h3 [id]="'me-sec-' + section.id">{{ section.title | t }}</h3>

          @for (g of section.groups; track g.group) {
            <div class="group" [attr.data-group]="g.group">
              <div class="inputs stack">
                @for (f of g.fields; track f.key) {
                  <div class="field">
                    <label [for]="'me-' + f.key">{{ f.label | t }}</label>
                    @if (f.kind === 'area') {
                      <textarea
                        [id]="'me-' + f.key"
                        rows="6"
                        [value]="draft()[f.key]"
                        [attr.aria-invalid]="invalid(g.group)"
                        [attr.aria-describedby]="describedBy(g.group)"
                        (input)="setValue(f.key, $any($event.target).value)"
                      ></textarea>
                    } @else if (f.kind === 'list') {
                      <textarea
                        [id]="'me-' + f.key"
                        rows="3"
                        [value]="draft()[f.key]"
                        [attr.aria-invalid]="invalid(g.group)"
                        [attr.aria-describedby]="describedBy(g.group, f.key)"
                        (input)="setValue(f.key, $any($event.target).value)"
                      ></textarea>
                      <span class="hint" [id]="'me-hint-' + f.key">{{
                        'metadata.edit.hint.lines' | t
                      }}</span>
                    } @else {
                      <input
                        [id]="'me-' + f.key"
                        [type]="f.kind === 'number' ? 'number' : 'text'"
                        [attr.inputmode]="f.kind === 'number' ? 'numeric' : null"
                        [attr.placeholder]="f.placeholder ? (f.placeholder | t) : null"
                        [value]="draft()[f.key]"
                        [attr.aria-invalid]="invalid(g.group)"
                        [attr.aria-describedby]="describedBy(g.group)"
                        (input)="setValue(f.key, $any($event.target).value)"
                      />
                    }
                  </div>
                }
                @if (errorsOf(g.group); as messages) {
                  @if (messages.length) {
                    <ul class="errors" [id]="'me-err-' + g.group">
                      @for (message of messages; track message) {
                        <li>{{ message }}</li>
                      }
                    </ul>
                  }
                }
              </div>
              <div class="side">
                <app-lock-toggle
                  [field]="g.group"
                  [locked]="locks()[g.group]"
                  (lockedChange)="setLock(g.group, $event)"
                />
                <app-provenance-badge [source]="book().metadata.fieldSources[g.group]" />
              </div>
            </div>
          }
        </section>
      }

      <div class="footer row">
        <span class="dirty" [class.on]="dirty()" aria-live="polite">
          @if (dirty()) {
            {{ 'metadata.edit.dirty' | t }}
          }
        </span>
        <button
          type="button"
          class="btn btn-secondary"
          data-testid="edit-cancel"
          (click)="cancel()"
        >
          {{ 'metadata.edit.cancel' | t }}
        </button>
        <button
          type="submit"
          class="btn btn-primary"
          data-testid="edit-save"
          [disabled]="!dirty() || saving()"
        >
          {{ (saving() ? 'metadata.edit.saving' : 'metadata.edit.save') | t }}
        </button>
      </div>

      @if (confirming()) {
        <div
          class="scrim"
          role="alertdialog"
          aria-modal="true"
          aria-labelledby="me-discard-title"
          aria-describedby="me-discard-body"
          (keydown.escape)="keepEditing($event)"
        >
          <div class="card card-pad stack dialog">
            <h2 id="me-discard-title">{{ 'metadata.edit.discard.title' | t }}</h2>
            <p id="me-discard-body" class="muted">{{ 'metadata.edit.discard.body' | t }}</p>
            <div class="row" style="justify-content: flex-end">
              <button
                type="button"
                class="btn btn-secondary"
                data-testid="discard-keep"
                (click)="keepEditing()"
              >
                {{ 'metadata.edit.discard.keep' | t }}
              </button>
              <button
                type="button"
                class="btn btn-danger"
                data-testid="discard-confirm"
                (click)="discard()"
              >
                {{ 'metadata.edit.discard.confirm' | t }}
              </button>
            </div>
          </div>
        </div>
      }
    </form>
  `,
  styles: `
    .heading {
      font-size: 20px;
    }

    .section {
      gap: 12px;
    }

    h3 {
      font-size: 13px;
      letter-spacing: 0.04em;
      text-transform: uppercase;
      color: var(--ink-muted);
      border-bottom: 1px solid var(--border);
      padding-bottom: 4px;
    }

    .group {
      display: grid;
      grid-template-columns: minmax(0, 1fr) auto;
      gap: 12px;
      align-items: start;
    }

    .inputs {
      gap: 10px;
    }

    .side {
      display: flex;
      flex-direction: column;
      align-items: flex-end;
      gap: 6px;
      padding-top: 22px;
    }

    /* The global hint colour is below 4.5:1 on the page background (WCAG 1.4.3). */
    .hint {
      color: var(--ink-muted);
    }

    .errors {
      margin: 0;
      padding-left: 18px;
      font-size: 13px;
      color: var(--danger, var(--ink));
    }

    [aria-invalid='true'] {
      border-color: var(--danger, var(--border-strong));
    }

    .footer {
      position: sticky;
      bottom: 0;
      justify-content: flex-end;
      gap: 8px;
      padding: 12px 0;
      background: var(--bg, var(--surface));
      border-top: 1px solid var(--border);
    }

    .dirty {
      margin-right: auto;
      font-size: 13px;
      color: var(--ink-muted);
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
      max-width: 420px;
    }
  `,
})
export class MetadataEdit {
  readonly book = input.required<Book>();
  /** The updated book, after a successful save. */
  readonly saved = output<Book>();
  /** Edit mode is over (cancelled or discarded). */
  readonly closed = output<void>();

  private readonly service = inject(MetadataService);
  private readonly i18n = inject(I18nService);
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef);
  private readonly injector = inject(Injector);

  readonly sections = SECTIONS;
  readonly draft = signal<Draft>(emptyDraft());
  readonly locks = signal<Locks>(emptyLocks());
  private baseline: Draft = this.draft();
  private baselineLocks: Locks = this.locks();

  readonly saving = signal(false);
  readonly confirming = signal(false);
  readonly attempted = signal(false);
  readonly error = signal<unknown>(null);

  private readonly dirtyKeys = computed(() =>
    FIELDS.filter(
      ({ key }) => !same(normalize(key, this.draft()[key]), normalize(key, this.baseline[key])),
    ).map((f) => f.key),
  );
  private readonly changedLocks = computed(() =>
    EDIT_GROUPS.filter((g) => this.locks()[g] !== this.baselineLocks[g]),
  );
  readonly dirty = computed(() => this.dirtyKeys().length > 0 || this.changedLocks().length > 0);

  /** Client-side checks, keyed by group. Shown once Save was attempted. */
  private readonly localErrors = computed(() => {
    const out: Partial<Record<MetadataGroup, string[]>> = {};
    const add = (group: MetadataGroup, message: string) => (out[group] ??= []).push(message);
    for (const { key, kind } of FIELDS) {
      const raw = this.draft()[key];
      if (key === 'title' && raw.trim() === '')
        add('title', this.i18n.t('metadata.error.titleRequired'));
      if (kind === 'number' && raw.trim() !== '' && !Number.isFinite(Number(raw.trim()))) {
        add(METADATA_VALUE_GROUP[key], this.i18n.t('metadata.error.number'));
      }
    }
    return out;
  });

  private readonly metadataError = computed(() => {
    const e = this.error();
    return e instanceof MetadataError ? e : null;
  });

  /** Anything that is not a field-level validation failure goes to the shared banner. */
  readonly generalError = computed(() => {
    const e = this.error();
    return e && !(e instanceof MetadataError && e.isValidation) ? (e as MetadataError) : null;
  });
  readonly generalMessages = computed(() => [...(this.metadataError()?.generalErrors ?? [])]);
  readonly summary = computed(() => {
    const server = this.metadataError();
    if (server?.isValidation) return this.i18n.t('metadata.error.VALIDATION_FAILED');
    if (this.attempted() && Object.keys(this.localErrors()).length) {
      return this.i18n.t('metadata.edit.invalid');
    }
    return null;
  });

  constructor() {
    // A changed book (push merge): adopt new values for fields the user has not touched.
    let first = true;
    effect(() => {
      const incoming = this.book();
      untracked(() => {
        if (first) {
          first = false;
          this.baseline = toDraft(incoming);
          this.baselineLocks = toLocks(incoming);
          this.draft.set(this.baseline);
          this.locks.set(this.baselineLocks);
        } else {
          this.rebase(incoming);
        }
      });
    });
    afterNextRender(
      () => this.host.nativeElement.querySelector<HTMLElement>('input, textarea')?.focus(),
      {
        injector: this.injector,
      },
    );
  }

  errorsOf(group: MetadataGroup): string[] {
    const out: string[] = [];
    if (this.attempted()) out.push(...(this.localErrors()[group] ?? []));
    out.push(...(this.metadataError()?.errorsFor(group) ?? []));
    return out;
  }

  invalid(group: MetadataGroup): 'true' | null {
    return this.errorsOf(group).length ? 'true' : null;
  }

  describedBy(group: MetadataGroup, key?: MetadataValueKey): string | null {
    const ids: string[] = [];
    if (key) ids.push(`me-hint-${key}`);
    if (this.errorsOf(group).length) ids.push(`me-err-${group}`);
    return ids.length ? ids.join(' ') : null;
  }

  setValue(key: MetadataValueKey, value: string): void {
    this.draft.update((d) => ({ ...d, [key]: value }));
  }

  setLock(group: EditGroup, locked: boolean): void {
    this.locks.update((l) => ({ ...l, [group]: locked }));
  }

  /** Esc: leave straight away when clean, ask first when there are unsaved changes. */
  onEscape(event: Event): void {
    event.stopPropagation();
    if (this.confirming()) return;
    this.cancel();
  }

  cancel(): void {
    if (this.saving()) return;
    if (this.dirty()) {
      this.confirming.set(true);
      afterNextRender(
        () =>
          this.host.nativeElement
            .querySelector<HTMLElement>('[data-testid="discard-keep"]')
            ?.focus(),
        { injector: this.injector },
      );
    } else {
      this.closed.emit();
    }
  }

  keepEditing(event?: Event): void {
    event?.stopPropagation();
    this.confirming.set(false);
    afterNextRender(
      () =>
        this.host.nativeElement.querySelector<HTMLElement>('[data-testid="edit-cancel"]')?.focus(),
      { injector: this.injector },
    );
  }

  discard(): void {
    this.confirming.set(false);
    this.closed.emit();
  }

  /** The minimal partial PUT body: changed keys plus changed locks. Null when nothing changed. */
  buildRequest(): MetadataUpdateRequest | null {
    if (!this.dirty()) return null;
    const request: Record<string, unknown> = {};
    const dirty = this.dirtyKeys();
    for (const key of dirty) request[key] = normalize(key, this.draft()[key]);
    // Clearing a series name clears the whole series (number and total need a name).
    if (dirty.includes('seriesName') && request['seriesName'] === null) {
      request['seriesNumber'] = null;
      request['seriesTotal'] = null;
    }
    for (const g of this.changedLocks()) request[lockKey(g)] = this.locks()[g];
    return request as MetadataUpdateRequest;
  }

  save(): void {
    if (this.saving()) return;
    this.attempted.set(true);
    if (Object.keys(this.localErrors()).length) {
      this.focusInvalid();
      return;
    }
    const request = this.buildRequest();
    if (!request) return;
    this.error.set(null);
    this.saving.set(true);
    this.service.update(this.book().id, request).subscribe({
      next: (updated) => {
        this.saving.set(false);
        this.saved.emit(updated);
      },
      error: (error: unknown) => {
        this.saving.set(false);
        this.error.set(error);
        this.focusInvalid();
      },
    });
  }

  private focusInvalid(): void {
    afterNextRender(
      () => this.host.nativeElement.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus(),
      { injector: this.injector },
    );
  }

  private rebase(incoming: Book): void {
    const next = toDraft(incoming);
    const nextLocks = toLocks(incoming);
    const draft = { ...this.draft() };
    for (const { key } of FIELDS) {
      const touched = !same(normalize(key, draft[key]), normalize(key, this.baseline[key]));
      if (!touched) draft[key] = next[key];
    }
    const locks = { ...this.locks() };
    for (const g of EDIT_GROUPS) {
      if (locks[g] === this.baselineLocks[g]) locks[g] = nextLocks[g];
    }
    this.baseline = next;
    this.baselineLocks = nextLocks;
    this.draft.set(draft);
    this.locks.set(locks);
  }
}
