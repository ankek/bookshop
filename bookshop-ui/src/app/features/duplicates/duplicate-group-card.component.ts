import {
  ChangeDetectionStrategy,
  Component,
  computed,
  inject,
  input,
  output,
  signal,
} from '@angular/core';

import type {
  DuplicateGroup,
  DuplicateMember,
  DuplicateView,
} from '../../core/api/duplicates.types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { BytesPipe } from '../../shared/pipes/bytes.pipe';
import { type KeeperReason, keeperReasons } from './duplicate-keeper-reason';

/**
 * One duplicate group: a reason header (match reasons shown once), a "why this
 * keeper" line and a comparison matrix (one column per copy, one row per
 * attribute, differing cells highlighted) with a keeper radio per column
 * (candidates), plus the per-group actions.
 * Presentational: the page owns selection, keeper choice and the requests.
 */
@Component({
  selector: 'app-duplicate-group-card',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    <article
      class="card card-pad stack group"
      [attr.aria-labelledby]="titleId()"
      [attr.data-testid]="'group-' + group().id"
    >
      <header class="spread head">
        <div class="row head-main">
          @if (mode() !== 'dismissed') {
            <input
              type="checkbox"
              class="pick"
              [attr.data-testid]="'group-select-' + group().id"
              [attr.aria-label]="'duplicates.card.select' | t: { title: keeperTitle() }"
              [checked]="selected()"
              [disabled]="busy()"
              (change)="selectedChange.emit($any($event.target).checked)"
            />
          }
          <h2 [id]="titleId()" class="title">{{ keeperTitle() }}</h2>
          <span
            class="chip"
            [class.chip-accent]="group().confidence === 'HIGH'"
            [attr.data-testid]="'group-confidence-' + group().id"
          >
            {{ 'duplicates.confidence.' + group().confidence | t }}
          </span>
        </div>
        <div class="row actions">
          @switch (mode()) {
            @case ('candidates') {
              <button
                type="button"
                class="btn btn-primary btn-sm"
                [attr.data-testid]="'group-hide-' + group().id"
                [disabled]="busy()"
                (click)="hide.emit()"
              >
                {{ 'duplicates.action.hideExtras' | t }}
              </button>
              <button
                type="button"
                class="btn btn-secondary btn-sm"
                [attr.data-testid]="'group-dismiss-' + group().id"
                [disabled]="busy()"
                (click)="dismiss.emit()"
              >
                {{ 'duplicates.action.dismiss' | t }}
              </button>
            }
            @case ('hidden') {
              <button
                type="button"
                class="btn btn-secondary btn-sm"
                [attr.data-testid]="'group-unhide-' + group().id"
                [disabled]="busy()"
                (click)="unhide.emit()"
              >
                {{ 'duplicates.action.unhideGroup' | t }}
              </button>
            }
            @case ('dismissed') {
              <button
                type="button"
                class="btn btn-secondary btn-sm"
                [attr.data-testid]="'group-undismiss-' + group().id"
                [disabled]="busy()"
                (click)="undismiss.emit()"
              >
                {{ 'duplicates.action.undo' | t }}
              </button>
            }
          }
        </div>
      </header>

      @if (group().keeperDeleted) {
        <p class="banner banner-warning" data-testid="keeper-removed">
          {{ 'duplicates.card.keeperRemoved' | t }}
        </p>
      }

      @if (reasonKeys().length) {
        <p class="row reasons" data-testid="group-reasons">
          <span class="muted small">{{ 'duplicates.card.matchedBy' | t }}</span>
          @for (r of reasonKeys(); track r) {
            <span class="chip">{{ 'duplicates.reason.' + r | t }}</span>
          }
        </p>
      }
      @if (hasDifferentIsbn()) {
        <p class="warn" data-testid="different-isbn">
          <span class="chip chip-warn">
            <span aria-hidden="true">!</span>
            {{ 'duplicates.card.differentIsbn' | t }}
          </span>
        </p>
      }
      @if (whyLine(); as why) {
        <p class="why small" data-testid="why-keeper">{{ why }}</p>
      }
      @if (showToggle()) {
        <label class="row toggle small">
          <input
            type="checkbox"
            data-testid="only-differences"
            [checked]="onlyDifferences()"
            (change)="onlyDiffs.set($any($event.target).checked)"
          />
          {{ 'duplicates.card.onlyDiffs' | t }}
        </label>
      }

      <div
        class="scroll"
        role="region"
        tabindex="0"
        [attr.aria-label]="'duplicates.card.compare' | t: { title: keeperTitle() }"
      >
        <table
          class="matrix"
          [class.has-covers]="hasCovers()"
          [attr.data-testid]="'matrix-' + group().id"
        >
          <caption class="sr-only">
            {{
              'duplicates.card.compare' | t: { title: keeperTitle() }
            }}
          </caption>
          <thead>
            <tr>
              <td class="corner"></td>
              @for (m of ordered(); track m.bookId; let i = $index) {
                <th
                  scope="col"
                  class="col-head"
                  [class.is-keeper]="m.bookId === effectiveKeeperId()"
                  [attr.data-testid]="'member-' + m.bookId"
                >
                  <div class="stack head-cell">
                    <div class="row head-top">
                      @if (m.coverUrl) {
                        <img class="cover" [src]="m.coverUrl" alt="" loading="lazy" />
                      }
                      <span class="copy-name">{{ 'duplicates.card.copy' | t: { n: i + 1 } }}</span>
                    </div>
                    <div class="row chips">
                      @if (m.bookId === effectiveKeeperId()) {
                        <span class="chip chip-accent">
                          {{
                            (mode() === 'candidates' && !group().keeperId
                              ? 'duplicates.badge.suggested'
                              : 'duplicates.badge.keeper'
                            ) | t
                          }}
                        </span>
                      } @else if (
                        mode() === 'candidates' && m.bookId === group().suggestedKeeperId
                      ) {
                        <span class="chip">{{ 'duplicates.badge.suggested' | t }}</span>
                      }
                      @if (m.hidden) {
                        <span class="chip">{{ 'duplicates.badge.hidden' | t }}</span>
                      }
                    </div>
                    @if (mode() === 'candidates') {
                      <label class="row keep">
                        <input
                          type="radio"
                          [name]="'keeper-' + group().id"
                          [attr.data-testid]="'keeper-' + m.bookId"
                          [attr.aria-label]="
                            'duplicates.card.keep' | t: { title: m.title, format: m.fileType }
                          "
                          [checked]="m.bookId === effectiveKeeperId()"
                          [disabled]="busy()"
                          (change)="keeperChange.emit(m.bookId)"
                        />
                        <span>{{ 'duplicates.card.keepShort' | t }}</span>
                      </label>
                    }
                    @if (titlesDiffer()) {
                      <strong class="col-title">{{ m.title }}</strong>
                    }
                    @if (authorsDiffer() && m.authors.length) {
                      <span class="muted small">{{ m.authors.join(', ') }}</span>
                    }
                    @if (mode() === 'hidden' && m.hidden) {
                      <button
                        type="button"
                        class="btn btn-ghost btn-sm"
                        [attr.data-testid]="'make-keeper-' + m.bookId"
                        [disabled]="busy()"
                        (click)="makeKeeper.emit(m.bookId)"
                      >
                        {{ 'duplicates.action.makeKeeper' | t }}
                      </button>
                    }
                  </div>
                </th>
              }
            </tr>
          </thead>
          <tbody>
            @for (row of visibleRows(); track row.key) {
              <tr>
                <th scope="row">{{ 'duplicates.matrix.row.' + row.key | t }}</th>
                @for (m of ordered(); track m.bookId; let i = $index) {
                  <td
                    [class.differs]="row.differs"
                    [class.is-keeper]="m.bookId === effectiveKeeperId()"
                    [class.mono]="row.key === 'isbn'"
                  >
                    @if (row.differs) {
                      <span class="sr-only">{{ 'duplicates.card.differs' | t }}: </span>
                    }
                    {{ row.values[i] }}
                  </td>
                }
              </tr>
            }
          </tbody>
        </table>
      </div>
    </article>
  `,
  styles: `
    :host {
      display: block;
      min-width: 0;

      /* The matrix scrolls inside its own container; its width must not widen the page. */
      contain: inline-size;
    }

    .head {
      flex-wrap: wrap;
      gap: 8px;
    }

    .head-main {
      min-width: 0;
      gap: 10px;
    }

    .title {
      margin: 0;
      font-size: 16px;
    }

    .pick,
    input[type='radio'] {
      width: 20px;
      height: 20px;
      margin: 0;
      flex: none;
    }

    .actions {
      flex-wrap: wrap;
      gap: 8px;
    }

    .reasons {
      flex-wrap: wrap;
      margin: 0;
      gap: 6px;
    }

    .warn {
      margin: 0;
    }

    .chip-warn {
      border-color: transparent;
      background: var(--warning-soft);
      color: var(--ink);
    }

    .why {
      margin: 0;
      color: var(--ink-muted);
    }

    .toggle {
      gap: 8px;
      cursor: pointer;
    }

    .toggle input {
      width: 16px;
      height: 16px;
      margin: 0;
    }

    .scroll {
      overflow-x: auto;
      border: 1px solid var(--border);
      border-radius: var(--radius);
      max-width: 100%;
    }

    .matrix {
      width: 100%;
      border-collapse: separate;
      border-spacing: 0;
      font-size: 14px;
    }

    .matrix th,
    .matrix td {
      min-width: 170px;
      padding: 8px 12px;
      border-bottom: 1px solid var(--border);
      text-align: left;
      vertical-align: top;
      background: var(--surface);
    }

    .matrix tbody tr:last-child th,
    .matrix tbody tr:last-child td {
      border-bottom: 0;
    }

    .matrix .corner,
    .matrix tbody th {
      position: sticky;
      left: 0;
      z-index: 1;
      min-width: 96px;
      width: 96px;
      color: var(--ink-muted);
      font-weight: 500;
      background: var(--surface-sunken);
    }

    .matrix .col-head {
      font-weight: 400;
    }

    .matrix .col-head.is-keeper {
      border-top: 3px solid var(--accent);
    }

    .matrix .is-keeper {
      background: var(--accent-soft);
    }

    .matrix td.differs {
      box-shadow: inset 3px 0 0 var(--warning);
      background: color-mix(in srgb, var(--warning-soft) 60%, var(--surface));
      font-weight: 500;
    }

    .head-cell {
      gap: 6px;
    }

    .head-top {
      gap: 8px;
      min-height: 22px;
    }

    .has-covers .head-top {
      min-height: 48px;
    }

    .copy-name {
      font-weight: 600;
    }

    .cover {
      width: 32px;
      height: 48px;
      flex: none;
      border-radius: 3px;
      object-fit: cover;
    }

    .col-title {
      overflow-wrap: anywhere;
    }

    .keep {
      gap: 8px;
      cursor: pointer;
    }

    .chips {
      flex-wrap: wrap;
      gap: 4px;
    }

    .small {
      font-size: 13px;
    }

    :focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }
  `,
})
export class DuplicateGroupCard {
  private readonly i18n = inject(I18nService);

  readonly group = input.required<DuplicateGroup>();
  readonly mode = input<DuplicateView>('candidates');
  readonly selected = input(false);
  /** The keeper the user picked; falls back to the stored keeper, then the suggestion. */
  readonly keeperId = input<number | null>(null);
  readonly busy = input(false);

  readonly selectedChange = output<boolean>();
  readonly keeperChange = output<number>();
  readonly hide = output<void>();
  readonly dismiss = output<void>();
  readonly unhide = output<void>();
  readonly undismiss = output<void>();
  readonly makeKeeper = output<number>();

  readonly effectiveKeeperId = computed(
    () => this.keeperId() ?? this.group().keeperId ?? this.group().suggestedKeeperId,
  );

  readonly keeperTitle = computed(() => {
    const id = this.effectiveKeeperId();
    const g = this.group();
    return (g.members.find((m) => m.bookId === id) ?? g.members[0])?.title ?? '';
  });

  readonly titleId = computed(() => 'dup-title-' + this.group().id.replace(/[^\w-]/g, ''));

  private readonly bytes = new BytesPipe();

  /** `null` = follow the default (on when more than 4 rows are equal). */
  protected readonly onlyDiffs = signal<boolean | null>(null);

  /** Stored or suggested keeper first; stable while the user is picking. */
  protected readonly ordered = computed(() => {
    const g = this.group();
    const first = g.keeperId ?? g.suggestedKeeperId;
    return [...g.members].sort((a, b) => +(b.bookId === first) - +(a.bookId === first));
  });

  protected readonly reasonKeys = computed(() => {
    const seen = new Set<string>();
    for (const m of this.group().members) for (const r of m.reasons) seen.add(r);
    return [...seen];
  });

  protected readonly hasCovers = computed(() => this.group().members.some((m) => !!m.coverUrl));

  protected readonly hasDifferentIsbn = computed(() =>
    this.group().members.some((m) => m.differentIsbn),
  );

  protected readonly titlesDiffer = computed(
    () => new Set(this.group().members.map((m) => m.title)).size > 1,
  );

  protected readonly authorsDiffer = computed(
    () => new Set(this.group().members.map((m) => m.authors.join('\u0000'))).size > 1,
  );

  protected readonly whyLine = computed(() => {
    const g = this.group();
    if (this.mode() !== 'candidates' || g.members.length < 2) return '';
    if (!g.members.some((m) => m.bookId === g.suggestedKeeperId)) return '';
    const reasons = keeperReasons(g);
    if (reasons.length === 0) return this.i18n.t('duplicates.why.fallback');
    return this.i18n.t('duplicates.why.prefix', {
      reasons: reasons.map((r) => this.whyLabel(r)).join(' \u00b7 '),
    });
  });

  private whyLabel(r: KeeperReason): string {
    switch (r) {
      case 'noDrm':
        return this.i18n.t('duplicates.why.noDrm');
      case 'looseFile':
        return this.i18n.t('duplicates.why.looseFile');
      case 'largestFile':
        return this.i18n.t('duplicates.why.largestFile');
    }
  }

  private readonly rows = computed(() => {
    const members = this.ordered();
    const dash = '\u2014';
    const defs: [string, (m: DuplicateMember) => string][] = [
      ['format', (m) => m.fileType],
      ['size', (m) => this.bytes.transform(m.sizeBytes)],
      [
        'location',
        (m) =>
          !m.inArchive
            ? this.i18n.t('duplicates.matrix.loose')
            : m.archiveName
              ? this.i18n.t('duplicates.card.inArchive', { name: m.archiveName })
              : this.i18n.t('duplicates.card.inArchiveUnnamed'),
      ],
      ['drm', (m) => this.i18n.t(m.drm ? 'duplicates.matrix.yes' : 'duplicates.matrix.no')],
      ['isbn', (m) => m.isbn13 ?? dash],
      ['language', (m) => m.language ?? dash],
      ['series', (m) => m.seriesNumber ?? dash],
      [
        'readBy',
        (m) =>
          m.readStatusCount === 0
            ? dash
            : m.readStatusCount === 1
              ? this.i18n.t('duplicates.matrix.readBy.one')
              : this.i18n.t('duplicates.matrix.readBy.other', { n: m.readStatusCount }),
      ],
    ];
    return defs.map(([key, get]) => {
      const values = members.map(get);
      return { key, values, differs: new Set(values).size > 1 };
    });
  });

  private readonly equalRows = computed(() => this.rows().filter((r) => !r.differs).length);

  /** The toggle only makes sense when some rows differ and some do not. */
  protected readonly showToggle = computed(
    () => this.equalRows() > 0 && this.equalRows() < this.rows().length,
  );

  protected readonly onlyDifferences = computed(
    () => this.showToggle() && (this.onlyDiffs() ?? this.equalRows() > 4),
  );

  protected readonly visibleRows = computed(() =>
    this.onlyDifferences() ? this.rows().filter((r) => r.differs) : this.rows(),
  );
}
