import {
  ChangeDetectionStrategy,
  Component,
  OnInit,
  computed,
  inject,
  input,
  signal,
} from '@angular/core';
import { RouterLink } from '@angular/router';

import { ApiError } from '../../core/api/api';
import { Author, Series } from '../../core/api/types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { CatalogService } from '../../core/services/catalog.service';
import { EmptyState } from '../../shared/components/empty-state';
import { ErrorBanner } from '../../shared/components/error-banner';

interface Entry {
  label: string;
  count: number;
  params: Record<string, string>;
}

/**
 * Authors and series share a screen: both are alphabetical lists of names that
 * link into a filtered book list, and giving them separate components would
 * duplicate that with nothing gained. `kind` comes from the route.
 */
@Component({
  selector: 'app-catalog-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, EmptyState, ErrorBanner, TranslatePipe],
  template: `
    <section class="stack">
      <header class="stack" style="gap: 2px">
        <h1>{{ (kind() === 'authors' ? 'books.catalog.authors' : 'books.catalog.series') | t }}</h1>
        <span class="muted">{{ subtitle() }}</span>
      </header>

      <app-error-banner [error]="error()" />

      @if (entries(); as list) {
        @if (list.length === 0) {
          <app-empty-state
            [heading]="'books.catalog.empty.title' | t"
            [description]="
              kind() === 'authors'
                ? ('books.catalog.empty.authors' | t)
                : ('books.catalog.empty.series' | t)
            "
          />
        } @else {
          <ul class="entries">
            @for (entry of list; track entry.label) {
              <li>
                <a class="entry card" routerLink="/books" [queryParams]="entry.params">
                  <span class="truncate">{{ entry.label }}</span>
                  <span class="count muted">{{ entry.count }}</span>
                </a>
              </li>
            }
          </ul>
        }
      } @else if (!error()) {
        <p class="muted">{{ 'books.catalog.loading' | t }}</p>
      }
    </section>
  `,
  styles: `
    .entries {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(260px, 1fr));
      gap: 10px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    .entry {
      display: flex;
      gap: 10px;
      align-items: center;
      justify-content: space-between;
      padding: 12px 14px;
      transition:
        border-color 0.12s ease,
        transform 0.12s ease;
    }

    .entry:hover {
      border-color: var(--accent);
      transform: translateY(-1px);
    }

    .count {
      font-size: 12px;
      font-variant-numeric: tabular-nums;
    }
  `,
})
export class CatalogPage implements OnInit {
  /** 'authors' or 'series', from the route's data. */
  readonly kind = input.required<'authors' | 'series'>();

  private readonly catalog = inject(CatalogService);
  private readonly i18n = inject(I18nService);

  readonly entries = signal<Entry[] | null>(null);
  readonly error = signal<ApiError | null>(null);

  readonly subtitle = computed(() => {
    const list = this.entries();
    if (!list) return ' ';
    const key = this.kind() === 'authors' ? 'authors' : 'series';
    return list.length === 1
      ? this.i18n.t(`books.catalog.count.${key}.one`)
      : this.i18n.t(`books.catalog.count.${key}.other`, { n: list.length });
  });

  // The route reuses this component for both kinds. A required input is not
  // readable until the first binding has been applied, so the load happens in
  // ngOnInit rather than the constructor; navigating between the two routes
  // re-creates the component, so reading it once is enough.
  ngOnInit(): void {
    if (this.kind() === 'authors') this.loadAuthors();
    else this.loadSeries();
  }

  private loadAuthors(): void {
    this.catalog.authors(0, 500).subscribe({
      next: (page) =>
        this.entries.set(
          page.content.map((author: Author) => ({
            label: author.name,
            count: author.bookCount,
            params: { author: author.name },
          })),
        ),
      error: (error: ApiError) => this.error.set(error),
    });
  }

  private loadSeries(): void {
    this.catalog.series(0, 500).subscribe({
      next: (page) =>
        this.entries.set(
          page.content.map((series: Series) => ({
            label: series.total
              ? `${series.name} (${series.bookCount}/${series.total})`
              : series.name,
            count: series.bookCount,
            params: { series: series.name, sort: 'seriesNumber,asc' },
          })),
        ),
      error: (error: ApiError) => this.error.set(error),
    });
  }
}
