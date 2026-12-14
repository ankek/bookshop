import { ChangeDetectionStrategy, Component, computed, inject, input } from '@angular/core';

import { I18nService } from '../../core/i18n/i18n.service';

let nextId = 0;

/**
 * "Match 72%": how well the stored identity agrees with the best online match
 * (FR-038, surface 9). The tooltip says it is identity agreement, not
 * completeness. A never-enriched book (`null`) shows no badge (A14).
 *
 * The meaning is the text, never the tint. The tooltip is a `title` for
 * pointer users and a visually hidden description tied in with
 * `aria-describedby` for assistive technology (`describe=false` drops it where
 * the badge repeats, e.g. in a candidate list).
 */
@Component({
  selector: 'app-confidence-badge',
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `
    @if (percent(); as p) {
      <span
        class="badge"
        data-testid="confidence-badge"
        [attr.title]="describe() ? tooltip() : null"
        [attr.aria-describedby]="describe() ? descId : null"
      >
        {{ p.text }}
      </span>
      @if (describe()) {
        <span class="sr-only" [id]="descId">{{ tooltip() }}</span>
      }
    }
  `,
  styles: `
    :host {
      display: inline-flex;
    }

    .badge {
      display: inline-flex;
      padding: 2px 8px;
      border: 1px solid var(--border-strong);
      border-radius: 999px;
      background: var(--surface-sunken);
      color: var(--ink);
      font-size: 12px;
      font-weight: 600;
      line-height: 18px;
      white-space: nowrap;
    }
  `,
})
export class ConfidenceBadge {
  /** 0..100, or null/undefined when the book was never assessed. */
  readonly score = input<number | null | undefined>(null);
  readonly describe = input(true);

  private readonly i18n = inject(I18nService);
  protected readonly descId = `confidence-desc-${nextId++}`;

  readonly percent = computed(() => {
    const score = this.score();
    if (score === null || score === undefined || !Number.isFinite(score)) return null;
    const value = Math.min(100, Math.max(0, Math.round(score)));
    return { value, text: this.i18n.t('metadata.confidence.badge', { score: value }) };
  });

  readonly tooltip = computed(() => this.i18n.t('metadata.confidence.tooltip'));
}
