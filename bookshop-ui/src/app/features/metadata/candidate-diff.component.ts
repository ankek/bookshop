import { ChangeDetectionStrategy, Component, computed, inject, input, model } from '@angular/core';

import {
  MetadataCandidate,
  MetadataGroup,
  MetadataUpdateRequest,
  lockKey,
} from '../../core/api/metadata.types';
import { BookMetadata } from '../../core/api/types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { BookCover } from '../../shared/components/book-cover';

/** The groups a candidate can fill, in display order. `cover` is handled separately. */
export const DIFF_GROUPS = [
  'title',
  'subtitle',
  'authors',
  'description',
  'publisher',
  'publishedDate',
  'series',
  'isbn',
  'pageCount',
  'language',
  'categories',
] as const satisfies readonly MetadataGroup[];

export type DiffGroup = (typeof DIFF_GROUPS)[number];

export interface DiffRow {
  group: DiffGroup;
  current: string;
  candidate: string;
  /** The candidate has a value for this group. */
  available: boolean;
  /** Available and different from the current value: only these get a tick. */
  differs: boolean;
  currentEmpty: boolean;
  locked: boolean;
}

/** `2019-03-01T00:00:00Z` or `2019-03-01` -> `2019-03-01`. */
function dateOnly(value: string | null | undefined): string {
  return value ? value.slice(0, 10) : '';
}

/** One display string per group for a book's metadata or a candidate's. */
type GroupValues = Partial<
  Pick<
    BookMetadata,
    | 'title'
    | 'subtitle'
    | 'authors'
    | 'description'
    | 'publisher'
    | 'publishedDate'
    | 'seriesName'
    | 'seriesNumber'
    | 'seriesTotal'
    | 'isbn10'
    | 'isbn13'
    | 'pageCount'
    | 'language'
    | 'categories'
  >
>;

export function groupText(group: DiffGroup, m: GroupValues): string {
  const text = (v: string | null | undefined) => (v ?? '').trim();
  switch (group) {
    case 'authors':
      return (m.authors ?? []).join(', ');
    case 'categories':
      return (m.categories ?? []).join(', ');
    case 'publishedDate':
      return dateOnly(m.publishedDate);
    case 'series': {
      const name = text(m.seriesName);
      const parts = [name];
      if (m.seriesNumber != null) parts.push(`#${m.seriesNumber}`);
      if (m.seriesTotal != null) parts.push(`/ ${m.seriesTotal}`);
      return name || m.seriesNumber != null || m.seriesTotal != null ? parts.join(' ').trim() : '';
    }
    case 'isbn':
      return [text(m.isbn13), text(m.isbn10)].filter(Boolean).join(' / ');
    case 'pageCount':
      return m.pageCount != null && m.pageCount > 0 ? String(m.pageCount) : '';
    default:
      return text(m[group]);
  }
}

/** One row per group the candidate has a value for. */
export function buildRows(book: BookMetadata, candidate: MetadataCandidate): DiffRow[] {
  const rows: DiffRow[] = [];
  for (const group of DIFF_GROUPS) {
    const cand = groupText(group, candidate.metadata as GroupValues);
    if (!cand) continue;
    const current = groupText(group, book);
    rows.push({
      group,
      current,
      candidate: cand,
      available: true,
      differs: current.toLowerCase() !== cand.toLowerCase(),
      currentEmpty: current === '',
      locked: book[lockKey(group)] === true,
    });
  }
  return rows;
}

/** Default ticks (pattern 5): empty current -> ticked; differing non-empty -> unticked. */
export function defaultTicks(rows: readonly DiffRow[]): Record<string, boolean> {
  const ticks: Record<string, boolean> = {};
  for (const row of rows) if (row.differs) ticks[row.group] = row.currentEmpty;
  return ticks;
}

/** Value keys for the ticked groups only; a candidate `null` never clears a stored value. */
export function requestFor(
  candidate: MetadataCandidate,
  ticks: Record<string, boolean>,
): MetadataUpdateRequest {
  const m = candidate.metadata;
  const out: MetadataUpdateRequest = {};
  const on = (g: DiffGroup) => ticks[g] === true;
  if (on('title') && m.title) out.title = m.title;
  if (on('subtitle') && m.subtitle) out.subtitle = m.subtitle;
  if (on('authors') && m.authors?.length) out.authors = m.authors;
  if (on('description') && m.description) out.description = m.description;
  if (on('publisher') && m.publisher) out.publisher = m.publisher;
  if (on('publishedDate') && m.publishedDate) out.publishedDate = dateOnly(m.publishedDate);
  if (on('series')) {
    if (m.seriesName) out.seriesName = m.seriesName;
    if (m.seriesNumber != null) out.seriesNumber = m.seriesNumber;
    if (m.seriesTotal != null) out.seriesTotal = m.seriesTotal;
  }
  if (on('isbn')) {
    if (m.isbn10) out.isbn10 = m.isbn10;
    if (m.isbn13) out.isbn13 = m.isbn13;
  }
  if (on('pageCount') && m.pageCount) out.pageCount = m.pageCount;
  if (on('language') && m.language) out.language = m.language;
  if (on('categories') && m.categories?.length) out.categories = m.categories;
  return out;
}

/** A candidate cover is previewed only from an https URL (A47); the server already filtered by host. */
export function isPreviewableCover(url: string | null | undefined): url is string {
  if (!url) return false;
  try {
    return new URL(url).protocol === 'https:';
  } catch {
    return false;
  }
}

/**
 * Side-by-side Current / Candidate table with a checkbox per differing field
 * (pattern 5). Presentational: the host owns the ticks through the two-way
 * `ticks` model and the cover tick through `coverTick`.
 */
@Component({
  selector: 'app-candidate-diff',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe, BookCover],
  template: `
    <table class="table" data-testid="diff-table">
      <caption class="sr-only">
        {{
          'metadata.fetch.diff.caption' | t
        }}
      </caption>
      <thead>
        <tr>
          <th scope="col" class="apply">{{ 'metadata.fetch.diff.apply' | t }}</th>
          <th scope="col">{{ 'metadata.fetch.diff.field' | t }}</th>
          <th scope="col">{{ 'metadata.fetch.diff.current' | t }}</th>
          <th scope="col">{{ 'metadata.fetch.diff.candidate' | t }}</th>
        </tr>
      </thead>
      <tbody>
        @for (row of rows(); track row.group) {
          <tr [attr.data-testid]="'diff-row-' + row.group">
            <td class="apply">
              @if (row.differs) {
                <input
                  type="checkbox"
                  [id]="'tick-' + row.group"
                  [attr.data-testid]="'tick-' + row.group"
                  [checked]="ticks()[row.group] === true"
                  (change)="toggle(row.group, $any($event.target).checked)"
                />
              }
            </td>
            <th scope="row">
              @if (row.differs) {
                <label [for]="'tick-' + row.group">{{ label(row.group) }}</label>
              } @else {
                {{ label(row.group) }}
              }
            </th>
            <td>
              @if (row.current) {
                <span class="value">{{ row.current }}</span>
              } @else {
                <span class="muted">{{ 'metadata.fetch.diff.empty' | t }}</span>
              }
              @if (row.locked) {
                <span class="note">{{ 'metadata.fetch.diff.locked' | t }}</span>
              }
            </td>
            <td>
              <span class="value">{{ row.candidate }}</span>
              @if (!row.differs) {
                <span class="note">{{ 'metadata.fetch.diff.same' | t }}</span>
              }
            </td>
          </tr>
        }
        @if (candidate().coverUrl) {
          <tr data-testid="diff-row-cover">
            <td class="apply">
              <input
                type="checkbox"
                id="tick-cover"
                data-testid="tick-cover"
                [checked]="coverTick()"
                (change)="coverTick.set($any($event.target).checked)"
              />
            </td>
            <th scope="row">
              <label for="tick-cover">{{ 'metadata.field.cover' | t }}</label>
            </th>
            <td>
              <app-book-cover class="cover" [bookId]="book().id" [title]="book().metadata.title" />
            </td>
            <td>
              @if (previewUrl(); as src) {
                <img
                  class="cover"
                  data-testid="cover-preview"
                  referrerpolicy="no-referrer"
                  [src]="src"
                  [alt]="'metadata.fetch.cover.alt' | t"
                />
              } @else {
                <span class="muted" data-testid="cover-placeholder">{{
                  'metadata.fetch.cover.unavailable' | t
                }}</span>
              }
            </td>
          </tr>
        }
      </tbody>
    </table>
    @if (rows().length === 0 && !candidate().coverUrl) {
      <p class="muted">{{ 'metadata.fetch.diff.none' | t }}</p>
    }
  `,
  styles: `
    :host {
      display: block;
    }

    .apply {
      width: 64px;
      text-align: center;
    }

    .apply input {
      width: 18px;
      height: 18px;
    }

    .value {
      overflow-wrap: anywhere;
    }

    .note {
      display: block;
      color: var(--ink-muted);
      font-size: 12px;
    }

    th[scope='row'] {
      text-transform: none;
      letter-spacing: 0;
      font-size: 13px;
      color: var(--ink);
    }

    .cover {
      display: block;
      width: 64px;
      max-height: 96px;
      border-radius: 4px;
      object-fit: contain;
    }

    input:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }
  `,
})
export class CandidateDiff {
  readonly book = input.required<{ id: number; metadata: BookMetadata }>();
  readonly candidate = input.required<MetadataCandidate>();
  /** Ticked groups (two-way). Absent = not offered or unticked. */
  readonly ticks = model<Record<string, boolean>>({});
  readonly coverTick = model(false);

  private readonly i18n = inject(I18nService);

  readonly rows = computed(() => buildRows(this.book().metadata, this.candidate()));
  readonly previewUrl = computed(() => {
    const url = this.candidate().coverUrl;
    return isPreviewableCover(url) ? url : null;
  });

  private readonly labels: Record<string, string> = {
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
  };

  label(group: string): string {
    return this.i18n.t(this.labels[group] ?? group);
  }

  toggle(group: string, on: boolean): void {
    this.ticks.update((t) => ({ ...t, [group]: on }));
  }
}
