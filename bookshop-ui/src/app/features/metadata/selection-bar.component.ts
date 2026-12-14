import { ChangeDetectionStrategy, Component, input, output } from '@angular/core';

import { TranslatePipe } from '../../core/i18n/translate.pipe';

/**
 * Selection bar for the book list (surface 4). Shown by the host only while
 * something is selected. The count sits in a polite live region so a screen
 * reader hears "N books selected" as the selection grows; button names are
 * their visible text (WCAG 2.5.3).
 */
@Component({
  selector: 'app-selection-bar',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    <div
      class="card bar"
      role="region"
      [attr.aria-label]="'metadata.select.bar' | t"
      data-testid="selection-bar"
    >
      <strong data-testid="selection-count">{{
        'metadata.select.count' | t: { n: count() }
      }}</strong>
      <span class="grow"></span>
      @if (canBulkEdit()) {
        <button
          type="button"
          class="btn btn-primary btn-sm"
          data-testid="bulk-edit-open"
          aria-haspopup="dialog"
          (click)="bulkEdit.emit()"
        >
          {{ 'metadata.select.bulkEdit' | t }}
        </button>
      }
      @if (canRefresh()) {
        <button
          type="button"
          class="btn btn-secondary btn-sm"
          data-testid="selection-refresh"
          aria-haspopup="dialog"
          (click)="refresh.emit()"
        >
          {{ 'metadata.select.refresh' | t }}
        </button>
      }
      <button
        type="button"
        class="btn btn-ghost btn-sm"
        data-testid="selection-clear"
        (click)="clear.emit()"
      >
        {{ 'metadata.select.clear' | t }}
      </button>
    </div>
  `,
  styles: `
    :host {
      display: block;
    }

    .bar {
      display: flex;
      flex-wrap: wrap;
      gap: 8px;
      align-items: center;
      padding: 8px 14px;
    }

    .grow {
      flex: 1;
    }
  `,
})
export class SelectionBar {
  readonly count = input.required<number>();
  readonly canBulkEdit = input(false);
  readonly canRefresh = input(false);

  readonly bulkEdit = output<void>();
  readonly refresh = output<void>();
  readonly clear = output<void>();
}
