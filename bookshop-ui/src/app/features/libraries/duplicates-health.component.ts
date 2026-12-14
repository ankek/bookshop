import { ChangeDetectionStrategy, Component, computed, inject, input } from '@angular/core';
import { RouterLink } from '@angular/router';

import type { DuplicateHealth } from '../../core/api/duplicates.types';
import { AuthService } from '../../core/auth/auth.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';

/**
 * Duplicate part of a library's health: "N possible duplicates -> Review duplicates" when there
 * are candidate groups (FR-043). The host passes `health.duplicates` (REST, replaced in
 * place by `/queue/library-health` frames). Hidden for non-managers and when there is
 * nothing to review.
 */
@Component({
  selector: 'app-duplicates-health',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, TranslatePipe],
  template: `
    @if (visible()) {
      <section
        class="row duplicates-health"
        data-testid="duplicates-health"
        [attr.aria-label]="'duplicates.health.title' | t"
      >
        <strong>{{ 'duplicates.health.title' | t }}</strong>
        <span class="count" data-testid="duplicates-health-count">
          {{
            (groups() === 1 ? 'duplicates.health.summaryOne' : 'duplicates.health.summary')
              | t: { count: groups() }
          }}
        </span>
        @if (hiddenBooks() > 0) {
          <span class="count muted">{{
            'duplicates.health.hidden' | t: { count: hiddenBooks() }
          }}</span>
        }
        <a
          class="btn btn-sm"
          [class.btn-primary]="primary()"
          [class.btn-secondary]="!primary()"
          data-testid="duplicates-health-review"
          [routerLink]="['/libraries', libraryId(), 'duplicates']"
          [attr.aria-label]="'duplicates.health.reviewLabel' | t: { library: libraryName() }"
        >
          {{ 'duplicates.health.review' | t }}
          <span aria-hidden="true">&rarr;</span>
        </a>
      </section>
    }
  `,
  styles: `
    .duplicates-health {
      flex-wrap: wrap;
      align-items: center;
      column-gap: 14px;
      row-gap: 6px;
      font-size: 13px;
    }

    .count {
      color: var(--ink-muted);
    }
  `,
})
export class DuplicatesHealthComponent {
  private readonly auth = inject(AuthService);

  /** `LibraryHealth.duplicates`. */
  readonly duplicates = input<DuplicateHealth | null | undefined>(null);
  readonly libraryId = input.required<number>();
  /** Used only for the accessible name of the Review link. */
  readonly libraryName = input('');
  /** True when the duplicates are the card's top reason: the Review link becomes the primary action. */
  readonly primary = input(false);

  readonly groups = computed(() => this.duplicates()?.candidateGroups ?? 0);
  readonly hiddenBooks = computed(() => this.duplicates()?.hiddenBooks ?? 0);
  readonly visible = computed(() => this.auth.can('CAN_MANAGE_LIBRARY') && this.groups() > 0);
}
