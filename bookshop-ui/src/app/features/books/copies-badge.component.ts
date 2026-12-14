import { ChangeDetectionStrategy, Component, input } from '@angular/core';

import { TranslatePipe } from '../../core/i18n/translate.pipe';

/**
 * "N other copies" chip shown on a keeper (grid card, list row, detail header).
 * Renders nothing unless the count is above zero. Text, not colour alone (FR-041).
 */
@Component({
  selector: 'app-copies-badge',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    @if (count() > 0) {
      <span
        class="chip"
        data-testid="copies-badge"
        [attr.aria-label]="'duplicates.copies.badge.label' | t: { n: count() }"
      >
        <svg
          aria-hidden="true"
          width="12"
          height="12"
          viewBox="0 0 16 16"
          fill="none"
          stroke="currentColor"
          stroke-width="1.5"
        >
          <rect x="5.5" y="5.5" width="8" height="8" rx="1.5" />
          <path d="M10.5 3.5v-.5a1 1 0 0 0-1-1h-6.5a1 1 0 0 0-1 1v6.5a1 1 0 0 0 1 1h.5" />
        </svg>
        {{
          (count() === 1 ? 'duplicates.copies.badge.one' : 'duplicates.copies.badge.other')
            | t: { n: count() }
        }}
      </span>
    }
  `,
})
export class CopiesBadge {
  readonly count = input<number>(0);
}
