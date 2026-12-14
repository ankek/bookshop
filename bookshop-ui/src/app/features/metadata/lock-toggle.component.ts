import { ChangeDetectionStrategy, Component, computed, inject, input, model } from '@angular/core';

import { MetadataGroup } from '../../core/api/metadata.types';
import { I18nService } from '../../core/i18n/i18n.service';

/** Literal keys (not built from the group) so the catalog-coverage spec can see them. */
export const FIELD_LABEL_KEYS: Record<MetadataGroup, string> = {
  title: 'metadata.field.title',
  subtitle: 'metadata.field.subtitle',
  authors: 'metadata.field.authors',
  description: 'metadata.field.description',
  publisher: 'metadata.field.publisher',
  publishedDate: 'metadata.field.publishedDate',
  series: 'metadata.field.series',
  isbn: 'metadata.field.isbn',
  pageCount: 'metadata.field.pageCount',
  language: 'metadata.field.language',
  categories: 'metadata.field.categories',
  tags: 'metadata.field.tags',
  cover: 'metadata.field.cover',
};

/**
 * Per-field lock: a toggle button (`aria-pressed`) named "Lock <field>".
 *
 * The accessible name stays the same in both states, as a toggle's should;
 * the state is carried by `aria-pressed` for assistive technology and by the
 * padlock's shape (shackle closed vs open) plus a filled background visually,
 * so it never depends on colour alone. Icon-only on purpose: a visible
 * "Locked" text would not be contained in the "Lock Title" name (WCAG 2.5.3).
 * The tooltip repeats name and state for pointer users.
 *
 * Two-way bindable: `[(locked)]="titleLocked"`.
 */
@Component({
  selector: 'app-lock-toggle',
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `
    <button
      type="button"
      class="lock"
      [class.on]="locked()"
      [attr.aria-pressed]="locked()"
      [attr.aria-label]="name()"
      [attr.title]="tooltip()"
      [attr.data-group]="field()"
      [disabled]="disabled()"
      (click)="toggle()"
    >
      <svg viewBox="0 0 16 16" width="16" height="16" aria-hidden="true" focusable="false">
        <rect x="3" y="7" width="10" height="7" rx="1.5" />
        @if (locked()) {
          <path data-shackle="closed" d="M5.5 7V5a2.5 2.5 0 0 1 5 0v2" />
        } @else {
          <path data-shackle="open" d="M5.5 7V5a2.5 2.5 0 0 1 5 0v-.5" />
        }
      </svg>
    </button>
  `,
  styles: `
    :host {
      display: inline-flex;
    }

    .lock {
      display: inline-grid;
      place-items: center;
      width: 28px;
      height: 28px;
      padding: 0;
      border: 1px solid var(--border-strong);
      border-radius: var(--radius);
      background: var(--surface);
      color: var(--ink-muted);
      cursor: pointer;
    }

    .lock:hover:not(:disabled) {
      background: var(--surface-hover);
      color: var(--ink);
    }

    .lock.on {
      border-color: var(--accent);
      background: var(--accent-soft);
      color: var(--accent);
    }

    .lock:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }

    svg {
      fill: none;
      stroke: currentColor;
      stroke-width: 1.5;
      stroke-linecap: round;
    }

    .lock.on rect {
      fill: currentColor;
    }
  `,
})
export class LockToggle {
  /** The group this lock controls; also supplies the default field label. */
  readonly field = input.required<MetadataGroup>();
  /** An already-localised field label, overriding the group's default. */
  readonly label = input<string | null>(null);
  readonly locked = model<boolean>(false);
  readonly disabled = input<boolean>(false);

  private readonly i18n = inject(I18nService);

  readonly fieldLabel = computed(() => this.label() ?? this.i18n.t(FIELD_LABEL_KEYS[this.field()]));
  readonly name = computed(() => this.i18n.t('metadata.lock.label', { field: this.fieldLabel() }));
  readonly tooltip = computed(
    () =>
      `${this.name()} (${this.i18n.t(this.locked() ? 'metadata.lock.locked' : 'metadata.lock.unlocked')})`,
  );

  toggle(): void {
    if (this.disabled()) return;
    this.locked.update((value) => !value);
  }
}
