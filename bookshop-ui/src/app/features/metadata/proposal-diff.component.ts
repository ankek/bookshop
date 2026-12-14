import { ChangeDetectionStrategy, Component, computed, inject, input, output } from '@angular/core';

import { Proposal, ProposalSkipReason } from '../../core/api/metadata.types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';

const REASON_KEYS: Record<ProposalSkipReason, string> = {
  LOCKED: 'metadata.review.skip.LOCKED',
  CHANGED: 'metadata.review.skip.CHANGED',
  EXPIRED: 'metadata.review.skip.EXPIRED',
  NOT_SELECTED: 'metadata.review.skip.NOT_SELECTED',
};

export function formatValue(value: unknown): string {
  if (value === null || value === undefined) return '';
  if (Array.isArray(value)) return value.map(formatValue).filter(Boolean).join(', ');
  if (typeof value === 'object') return JSON.stringify(value);
  return String(value);
}

/**
 * Per-field diff of one proposal: current value, proposed value, a tick to
 * include the field, and a per-field approve button. Skip reasons from a
 * previous apply show inline beside the field they belong to.
 */
@Component({
  selector: 'app-proposal-diff',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    <ul class="diff" role="list" [attr.aria-label]="'metadata.review.diff' | t">
      @for (row of rows(); track row.field) {
        <li class="row-f" [attr.data-testid]="'field-' + row.field">
          <label class="pick">
            <input
              type="checkbox"
              [attr.data-testid]="'field-check-' + row.field"
              [checked]="row.selected"
              (change)="toggled.emit(row.field)"
            />
            <strong>{{ row.label }}</strong>
          </label>
          <span class="vals">
            <span class="cur" [attr.data-testid]="'field-current-' + row.field">
              <span class="sr-only">{{ 'metadata.review.current' | t }}: </span
              >{{ row.current || ('metadata.review.empty' | t) }}
            </span>
            <span aria-hidden="true">→</span>
            <span class="new" [attr.data-testid]="'field-proposed-' + row.field">
              <span class="sr-only">{{ 'metadata.review.proposed' | t }}: </span
              >{{ row.proposed || ('metadata.review.empty' | t) }}
            </span>
          </span>
          @if (row.skip; as s) {
            <span class="skip" [attr.data-testid]="'field-skip-' + row.field">{{ s }}</span>
          }
          <button
            type="button"
            class="btn btn-ghost btn-sm"
            [attr.data-testid]="'field-approve-' + row.field"
            [attr.aria-label]="row.approveLabel"
            (click)="approveField.emit(row.field)"
          >
            {{ 'metadata.review.approveField' | t }}
          </button>
        </li>
      }
    </ul>
  `,
  styles: `
    .diff {
      display: grid;
      gap: 6px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    .row-f {
      display: grid;
      grid-template-columns: 150px 1fr auto;
      gap: 4px 12px;
      align-items: baseline;
    }

    .pick {
      display: flex;
      gap: 8px;
      align-items: center;
    }

    .vals {
      display: flex;
      flex-wrap: wrap;
      gap: 8px;
      min-width: 0;
      overflow-wrap: anywhere;
    }

    .cur {
      color: var(--ink-muted);
      text-decoration: line-through;
    }

    .skip {
      grid-column: 2 / 4;
      color: var(--danger, #a12020);
      font-size: 13px;
    }
  `,
})
export class ProposalDiff {
  readonly proposal = input.required<Proposal>();
  /** Field names currently ticked. */
  readonly selected = input<ReadonlySet<string>>(new Set());
  /** Skips reported by the last apply. */
  readonly skipped = input<readonly { field: string; reason: ProposalSkipReason }[]>([]);

  readonly toggled = output<string>();
  readonly approveField = output<string>();

  private readonly i18n = inject(I18nService);

  readonly rows = computed(() =>
    this.proposal().fields.map((f) => {
      const key = `metadata.field.${f.field}`;
      const translated = this.i18n.t(key);
      const label = translated === key ? f.field : translated;
      const skip = this.skipped().find((s) => s.field === f.field);
      return {
        field: f.field,
        label,
        current: formatValue(f.current),
        proposed: formatValue(f.proposed),
        selected: this.selected().has(f.field),
        skip: skip ? this.i18n.t(REASON_KEYS[skip.reason] ?? skip.reason) : null,
        approveLabel: this.i18n.t('metadata.review.approveFieldAria', { field: label }),
      };
    }),
  );
}
