import { ChangeDetectionStrategy, Component, computed, inject, input, output } from '@angular/core';

import { Page } from '../../core/api/types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';

/**
 * Paginator over the server's page envelope (§4).
 *
 * Page numbers on the wire are zero-based; the ones shown here are not,
 * because no reader thinks of the first page as page 0.
 */
@Component({
  selector: 'app-paginator',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    @if (page(); as p) {
      <nav class="pager" [attr.aria-label]="'books.paginator.label' | t">
        <span class="muted">{{ summary() }}</span>
        <span class="row">
          <button class="btn btn-secondary btn-sm" [disabled]="p.first" (click)="go.emit(0)">
            {{ 'books.paginator.first' | t }}
          </button>
          <button
            class="btn btn-secondary btn-sm"
            [disabled]="p.first"
            (click)="go.emit(p.number - 1)"
          >
            {{ 'books.paginator.previous' | t }}
          </button>
          <span class="current">{{
            'books.paginator.page' | t: { n: p.number + 1, total: p.totalPages || 1 }
          }}</span>
          <button
            class="btn btn-secondary btn-sm"
            [disabled]="p.last"
            (click)="go.emit(p.number + 1)"
          >
            {{ 'books.paginator.next' | t }}
          </button>
          <button
            class="btn btn-secondary btn-sm"
            [disabled]="p.last"
            (click)="go.emit(p.totalPages - 1)"
          >
            {{ 'books.paginator.last' | t }}
          </button>
        </span>
      </nav>
    }
  `,
  styles: `
    .pager {
      display: flex;
      flex-wrap: wrap;
      gap: 12px;
      align-items: center;
      justify-content: space-between;
      padding: 14px 2px;
      font-size: 13px;
    }

    .pager .row {
      flex-wrap: wrap;
      min-width: 0;
    }

    .current {
      padding: 0 6px;
      color: var(--ink-muted);
    }
  `,
})
export class Paginator {
  readonly page = input.required<Page<unknown> | null>();
  readonly go = output<number>();

  private readonly i18n = inject(I18nService);

  readonly summary = computed(() => {
    const p = this.page();
    if (!p || p.empty) return this.i18n.t('books.paginator.none');
    const from = p.number * p.size + 1;
    const to = from + p.numberOfElements - 1;
    return this.i18n.t('books.paginator.range', { from, to, total: p.totalElements });
  });
}
