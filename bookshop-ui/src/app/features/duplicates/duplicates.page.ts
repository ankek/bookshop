import {
  ChangeDetectionStrategy,
  Component,
  DestroyRef,
  computed,
  inject,
  signal,
} from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { ActivatedRoute } from '@angular/router';
import { Observable } from 'rxjs';

import { ApiError } from '../../core/api/api';
import type { ApiErrorCode } from '../../core/api/types';
import {
  DUPLICATES_DEFAULT_PAGE_SIZE,
  DuplicateConfidenceFilter,
  DuplicateGroup,
  DuplicateHideGroup,
  DuplicatePage,
  DuplicateView,
} from '../../core/api/duplicates.types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { DuplicatesService } from '../../core/services/duplicates.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { DuplicateGroupCard } from './duplicate-group-card.component';
import { DuplicatesConfirm, DuplicatesConfirmEntry } from './duplicates-confirm.component';

const VIEWS: readonly DuplicateView[] = ['candidates', 'hidden', 'dismissed'];
const CONFIDENCES: readonly DuplicateConfidenceFilter[] = ['all', 'high', 'low'];

/**
 * Duplicate review page (`/libraries/:id/duplicates`): Candidates, Hidden and
 * Dismissed tabs, a confidence filter, group cards, a sticky bulk bar and a
 * confirm dialog for bulk hides. Nothing is pre-selected; "Select all
 * high-confidence" is the only bulk shortcut and never touches LOW groups.
 */
@Component({
  selector: 'app-duplicates-page',
  imports: [TranslatePipe, DuplicateGroupCard, DuplicatesConfirm],
  changeDetection: ChangeDetectionStrategy.OnPush,
  template: `
    <section class="page stack">
      <header class="stack">
        <h1>{{ 'duplicates.title' | t }}</h1>
        <p class="muted">{{ 'duplicates.subtitle' | t }}</p>
      </header>

      @if (forbidden()) {
        <div class="banner banner-error" role="alert" data-testid="forbidden">
          {{ 'duplicates.forbidden' | t }}
        </div>
      } @else {
        <div class="spread bar">
          <div class="row tabs" role="tablist" [attr.aria-label]="'duplicates.tablist' | t">
            @for (v of views; track v) {
              <button
                type="button"
                role="tab"
                class="tab"
                [id]="'dup-tab-' + v"
                [attr.data-testid]="'tab-' + v"
                [attr.aria-selected]="view() === v"
                [attr.aria-controls]="'dup-panel'"
                [attr.tabindex]="view() === v ? 0 : -1"
                (click)="selectView(v)"
                (keydown)="onTabKey($event, v)"
              >
                {{ tabLabel(v) }}
              </button>
            }
          </div>

          @if (view() === 'candidates') {
            <div class="row filters">
              <div
                role="group"
                class="row seg"
                [attr.aria-label]="'duplicates.confidence.label' | t"
              >
                @for (c of confidences; track c) {
                  <button
                    type="button"
                    class="btn btn-sm"
                    [class.btn-primary]="confidence() === c"
                    [class.btn-secondary]="confidence() !== c"
                    [attr.data-testid]="'confidence-' + c"
                    [attr.aria-pressed]="confidence() === c"
                    (click)="selectConfidence(c)"
                  >
                    {{ 'duplicates.confidence.' + c | t }}
                  </button>
                }
              </div>
              <button
                type="button"
                class="btn btn-ghost btn-sm"
                data-testid="select-high"
                [disabled]="!hasHigh()"
                (click)="selectAllHigh()"
              >
                {{ 'duplicates.action.selectHigh' | t }}
              </button>
            </div>
          }
        </div>

        <p class="sr-only" role="status" aria-live="polite" data-testid="live">{{ live() }}</p>

        @if (actionError(); as msg) {
          <div class="banner banner-error" role="alert" data-testid="action-error">{{ msg }}</div>
        }

        <div
          id="dup-panel"
          role="tabpanel"
          [attr.aria-labelledby]="'dup-tab-' + view()"
          class="stack"
        >
          @if (loadError()) {
            <div class="banner banner-error stack" role="alert" data-testid="load-error">
              <span>{{ 'duplicates.error.load' | t }}</span>
              <button type="button" class="btn btn-secondary btn-sm" (click)="load()">
                {{ 'duplicates.retry' | t }}
              </button>
            </div>
          } @else if (loading() && !result()) {
            <p class="muted" role="status" data-testid="loading">{{ 'duplicates.loading' | t }}</p>
          } @else if (groups().length === 0) {
            <p class="muted" data-testid="empty">{{ 'duplicates.empty.' + view() | t }}</p>
          } @else {
            @for (g of groups(); track g.id) {
              <app-duplicate-group-card
                [group]="g"
                [mode]="view()"
                [selected]="selected().has(g.id)"
                [keeperId]="keepers()[g.id] ?? null"
                [busy]="busy()"
                (selectedChange)="toggle(g.id, $event)"
                (keeperChange)="chooseKeeper(g.id, $event)"
                (hide)="hideOne(g)"
                (dismiss)="dismissOne(g)"
                (unhide)="unhideOne(g)"
                (undismiss)="undismissOne(g)"
                (makeKeeper)="makeKeeper($event)"
              />
            }

            @if (pageCount() > 1) {
              <nav class="row pager" [attr.aria-label]="'duplicates.pager.label' | t">
                <button
                  type="button"
                  class="btn btn-secondary btn-sm"
                  data-testid="page-prev"
                  [disabled]="page() === 0"
                  (click)="goTo(page() - 1)"
                >
                  &lsaquo;
                </button>
                <span data-testid="page-label">{{ page() + 1 }} / {{ pageCount() }}</span>
                <button
                  type="button"
                  class="btn btn-secondary btn-sm"
                  data-testid="page-next"
                  [disabled]="page() + 1 >= pageCount()"
                  (click)="goTo(page() + 1)"
                >
                  &rsaquo;
                </button>
              </nav>
            }
          }
        </div>

        @if (selected().size > 0 && view() !== 'dismissed') {
          <div
            class="card card-pad row bulk"
            role="region"
            [attr.aria-label]="'duplicates.bulk.bar' | t"
            data-testid="bulk-bar"
          >
            <span data-testid="bulk-count">{{
              'duplicates.bulk.selected' | t: { groups: groupsText(selected().size) }
            }}</span>
            @if (view() === 'candidates') {
              <button
                type="button"
                class="btn btn-primary"
                data-testid="bulk-hide"
                [disabled]="busy()"
                (click)="openConfirm()"
              >
                {{ 'duplicates.bulk.hide' | t: { groups: groupsText(selected().size) } }}
              </button>
            } @else {
              <button
                type="button"
                class="btn btn-primary"
                data-testid="bulk-unhide"
                [disabled]="busy()"
                (click)="unhideSelected()"
              >
                {{ 'duplicates.bulk.unhide' | t: { groups: groupsText(selected().size) } }}
              </button>
            }
            <button
              type="button"
              class="btn btn-ghost"
              data-testid="bulk-clear"
              (click)="clearSelection()"
            >
              {{ 'duplicates.action.clearSelection' | t }}
            </button>
          </div>
        }

        @if (confirmOpen()) {
          <app-duplicates-confirm
            [entries]="confirmEntries()"
            (confirmed)="confirmHide()"
            (cancelled)="confirmOpen.set(false)"
          />
        }
      }
    </section>
  `,
  styles: `
    .bar {
      flex-wrap: wrap;
      gap: 12px;
    }

    .tabs,
    .filters,
    .seg {
      flex-wrap: wrap;
      gap: 6px;
    }

    .tab {
      min-height: 32px;
      padding: 6px 14px;
      border: 1px solid var(--border);
      border-radius: 999px;
      background: var(--surface);
      color: var(--ink);
      cursor: pointer;
    }

    .tab[aria-selected='true'] {
      border-color: var(--accent);
      background: var(--accent-soft);
      color: var(--accent);
      font-weight: 600;
    }

    .pager {
      justify-content: center;
      gap: 12px;
    }

    .bulk {
      position: sticky;
      z-index: 10;
      bottom: 12px;
      flex-wrap: wrap;
      gap: 12px;
      box-shadow: var(--shadow-lifted);
    }

    :focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }
  `,
})
export class DuplicatesPage {
  private readonly route = inject(ActivatedRoute);
  private readonly service = inject(DuplicatesService);
  private readonly libraries = inject(LibrariesService);
  private readonly i18n = inject(I18nService);
  private readonly destroyRef = inject(DestroyRef);

  /** Library id from the route. */
  readonly libraryId = Number(this.route.snapshot.paramMap.get('id'));

  protected readonly views = VIEWS;
  protected readonly confidences = CONFIDENCES;

  readonly view = signal<DuplicateView>('candidates');
  readonly confidence = signal<DuplicateConfidenceFilter>('all');
  readonly page = signal(0);
  readonly result = signal<DuplicatePage | null>(null);
  readonly loading = signal(false);
  readonly loadError = signal(false);
  readonly forbidden = signal(false);
  readonly actionError = signal<string | null>(null);
  readonly busy = signal(false);
  readonly live = signal('');
  readonly selected = signal<ReadonlySet<string>>(new Set());
  readonly keepers = signal<Readonly<Record<string, number>>>({});
  readonly confirmOpen = signal(false);
  private readonly counts = signal<{ candidates: number | null; hidden: number | null }>({
    candidates: null,
    hidden: null,
  });

  readonly groups = computed(() => this.result()?.items ?? []);
  readonly pageCount = computed(() => {
    const r = this.result();
    return r ? Math.max(1, Math.ceil(r.total / (r.size || DUPLICATES_DEFAULT_PAGE_SIZE))) : 1;
  });
  readonly hasHigh = computed(() => this.groups().some((g) => g.confidence === 'HIGH'));

  /** Per selected group: the keeper the user chose and the other members to hide. */
  readonly hidePlan = computed<{ group: DuplicateGroup; keeperId: number; bookIds: number[] }[]>(
    () =>
      this.groups()
        .filter((g) => this.selected().has(g.id))
        .map((g) => {
          const keeperId = this.keeperOf(g);
          return {
            group: g,
            keeperId,
            bookIds: g.members
              .filter((m) => m.bookId !== keeperId && !m.hidden)
              .map((m) => m.bookId),
          };
        })
        .filter((p) => p.bookIds.length > 0),
  );

  readonly confirmEntries = computed<DuplicatesConfirmEntry[]>(() =>
    this.hidePlan().map((p) => ({
      title: p.group.members.find((m) => m.bookId === p.keeperId)?.title ?? '',
      hideCount: p.bookIds.length,
    })),
  );

  private requestSeq = 0;

  constructor() {
    this.load();
    this.loadCounts();
    this.service
      .changes(() => this.libraryId)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe(() => {
        this.load(true);
        this.loadCounts();
      });
  }

  load(quiet = false): void {
    const seq = ++this.requestSeq;
    if (!quiet) this.loading.set(true);
    this.loadError.set(false);
    const view = this.view();
    this.service
      .list(this.libraryId, {
        view,
        confidence: view === 'candidates' ? this.confidence() : undefined,
        page: this.page(),
        size: DUPLICATES_DEFAULT_PAGE_SIZE,
      })
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: (r) => {
          if (seq !== this.requestSeq) return;
          if (r.items.length === 0 && this.page() > 0 && r.total > 0) {
            this.page.set(Math.max(0, Math.ceil(r.total / (r.size || 1)) - 1));
            this.load(quiet);
            return;
          }
          this.result.set(r);
          this.loading.set(false);
          const ids = new Set(r.items.map((g) => g.id));
          this.selected.update((s) => new Set([...s].filter((id) => ids.has(id))));
          // A quiet reload follows an action whose own confirmation is in the
          // live region; overwriting it would hide the result from screen readers.
          if (!quiet) this.live.set(this.resultsText(r.items.length));
        },
        error: (e: unknown) => {
          if (seq !== this.requestSeq) return;
          this.loading.set(false);
          if (e instanceof ApiError && e.code === 'FORBIDDEN') this.forbidden.set(true);
          else this.loadError.set(true);
        },
      });
  }

  private loadCounts(): void {
    this.libraries
      .health(this.libraryId)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: (h) =>
          this.counts.set({
            candidates: h.duplicates?.candidateGroups ?? null,
            hidden: h.duplicates?.hiddenBooks ?? null,
          }),
        error: () => undefined,
      });
  }

  protected tabLabel(v: DuplicateView): string {
    if (v === 'dismissed') return this.i18n.t('duplicates.tab.dismissed');
    const count = this.counts()[v];
    const shown = count ?? (this.view() === v ? (this.result()?.total ?? 0) : 0);
    return this.i18n.t(`duplicates.tab.${v}`, { count: shown });
  }

  protected groupsText(n: number): string {
    return n === 1
      ? this.i18n.t('duplicates.groups.one')
      : this.i18n.t('duplicates.groups.other', { n });
  }

  private booksText(n: number): string {
    return n === 1
      ? this.i18n.t('duplicates.books.one')
      : this.i18n.t('duplicates.books.other', { n });
  }

  private resultsText(n: number): string {
    return n === 1
      ? this.i18n.t('duplicates.live.results.one')
      : this.i18n.t('duplicates.live.results.other', { n });
  }

  selectView(v: DuplicateView): void {
    if (v === this.view()) return;
    this.view.set(v);
    this.resetPaging();
  }

  selectConfidence(c: DuplicateConfidenceFilter): void {
    if (c === this.confidence()) return;
    this.confidence.set(c);
    this.resetPaging();
  }

  goTo(page: number): void {
    this.page.set(Math.max(0, Math.min(page, this.pageCount() - 1)));
    this.selected.set(new Set());
    this.load();
  }

  protected onTabKey(event: KeyboardEvent, v: DuplicateView): void {
    const i = VIEWS.indexOf(v);
    let next: number | null = null;
    if (event.key === 'ArrowRight') next = (i + 1) % VIEWS.length;
    else if (event.key === 'ArrowLeft') next = (i + VIEWS.length - 1) % VIEWS.length;
    else if (event.key === 'Home') next = 0;
    else if (event.key === 'End') next = VIEWS.length - 1;
    if (next === null) return;
    event.preventDefault();
    this.selectView(VIEWS[next]);
    (event.currentTarget as HTMLElement).parentElement
      ?.querySelectorAll<HTMLElement>('[role="tab"]')
      [next]?.focus();
  }

  private resetPaging(): void {
    this.page.set(0);
    this.selected.set(new Set());
    this.confirmOpen.set(false);
    this.actionError.set(null);
    this.result.set(null);
    this.load();
  }

  toggle(id: string, on: boolean): void {
    this.selected.update((s) => {
      const next = new Set(s);
      if (on) next.add(id);
      else next.delete(id);
      return next;
    });
  }

  clearSelection(): void {
    this.selected.set(new Set());
  }

  /** Explicit shortcut: selects HIGH groups on this page only. LOW groups are never selected. */
  selectAllHigh(): void {
    this.selected.set(
      new Set(
        this.groups()
          .filter((g) => g.confidence === 'HIGH')
          .map((g) => g.id),
      ),
    );
  }

  chooseKeeper(groupId: string, bookId: number): void {
    this.keepers.update((k) => ({ ...k, [groupId]: bookId }));
  }

  private keeperOf(g: DuplicateGroup): number {
    return this.keepers()[g.id] ?? g.keeperId ?? g.suggestedKeeperId;
  }

  private planFor(g: DuplicateGroup): DuplicateHideGroup {
    const keeperId = this.keeperOf(g);
    return {
      keeperId,
      bookIds: g.members.filter((m) => m.bookId !== keeperId && !m.hidden).map((m) => m.bookId),
    };
  }

  openConfirm(): void {
    if (this.hidePlan().length > 0) this.confirmOpen.set(true);
  }

  confirmHide(): void {
    const plan = this.hidePlan();
    this.confirmOpen.set(false);
    this.hide(plan.map((p) => ({ keeperId: p.keeperId, bookIds: p.bookIds })));
  }

  hideOne(g: DuplicateGroup): void {
    const p = this.planFor(g);
    if (p.bookIds.length > 0) this.hide([p]);
  }

  private hide(groups: DuplicateHideGroup[]): void {
    if (groups.length === 0) return;
    this.run(this.service.hide(this.libraryId, { groups }), (r) =>
      this.i18n.t('duplicates.live.hidden', {
        books: this.booksText(r.hidden),
        groups: this.groupsText(groups.length),
      }),
    );
  }

  dismissOne(g: DuplicateGroup): void {
    this.run(
      this.service.dismiss(
        this.libraryId,
        g.members.map((m) => m.bookId),
      ),
      () => this.i18n.t('duplicates.live.dismissed'),
    );
  }

  undismissOne(g: DuplicateGroup): void {
    this.run(
      this.service.undismiss(
        this.libraryId,
        g.members.map((m) => m.bookId),
      ),
      () => this.i18n.t('duplicates.live.undismissed'),
    );
  }

  unhideOne(g: DuplicateGroup): void {
    this.unhide(g.members.filter((m) => m.hidden).map((m) => m.bookId));
  }

  unhideSelected(): void {
    this.unhide(
      this.groups()
        .filter((g) => this.selected().has(g.id))
        .flatMap((g) => g.members.filter((m) => m.hidden).map((m) => m.bookId)),
    );
  }

  private unhide(ids: number[]): void {
    if (ids.length === 0) return;
    this.run(this.service.unhide(this.libraryId, ids), (r) =>
      this.i18n.t('duplicates.live.unhidden', { books: this.booksText(r.hidden) }),
    );
  }

  makeKeeper(copyId: number): void {
    this.run(this.service.setKeeper(copyId), () => this.i18n.t('duplicates.live.keeper'));
  }

  private run<T>(request: Observable<T>, message: (result: T) => string): void {
    this.busy.set(true);
    this.actionError.set(null);
    request.pipe(takeUntilDestroyed(this.destroyRef)).subscribe({
      next: (r) => {
        this.busy.set(false);
        this.selected.set(new Set());
        this.live.set(message(r));
        this.load(true);
        this.loadCounts();
      },
      error: (e: unknown) => {
        this.busy.set(false);
        this.actionError.set(this.errorText(e));
      },
    });
  }

  private errorText(e: unknown): string {
    const code: ApiErrorCode | '' = e instanceof ApiError ? e.code : '';
    if (code === 'FORBIDDEN') return this.i18n.t('duplicates.error.forbidden');
    if (code === 'DUPLICATE_KEEPER_INVALID') return this.i18n.t('duplicates.error.keeperInvalid');
    if (code === 'DUPLICATE_STATE_CONFLICT') return this.i18n.t('duplicates.error.stateConflict');
    return this.i18n.t('duplicates.error.action');
  }
}
