import {
  ChangeDetectionStrategy,
  Component,
  DestroyRef,
  ElementRef,
  HostListener,
  Injector,
  afterNextRender,
  computed,
  inject,
  signal,
} from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import { filter } from 'rxjs/operators';

import {
  Proposal,
  ProposalApplyResponse,
  ProposalApplyResult,
  ProposalQuery,
} from '../../core/api/metadata.types';
import { Library, isTerminal } from '../../core/api/types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { LibrariesService } from '../../core/services/libraries.service';
import { ProposalsService } from '../../core/services/proposals.service';
import { TasksService } from '../../core/services/tasks.service';
import { ProposalDiff } from './proposal-diff.component';
import { REVIEW_SHORTCUTS, ReviewAction, actionForKey } from './review-shortcuts';

const PAGE_SIZE = 20;
const DEFAULT_BULK_MIN = 90;

interface LogEntry {
  id: string;
  text: string;
}

/**
 * Review screen (`/metadata/review`, surface 7, pattern 4). Pending proposals
 * sorted by match score with library / score / run filters, a per-field diff,
 * per-field and per-book approve and reject, and "Approve all >= N" (the
 * service repeats until the server reports nothing remaining). Keyboard:
 * j/k move, a approve, r reject, Space expand, ? help; each has a button and a
 * visible hint. Needs `CAN_BULK_METADATA_REFRESH` (route guard).
 */
@Component({
  selector: 'app-review-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe, ProposalDiff, RouterLink],
  template: `
    <section class="stack" data-testid="review-page">
      <header class="row head">
        <h1>{{ 'metadata.review.title' | t }}</h1>
        <button
          type="button"
          class="btn btn-ghost btn-sm"
          data-testid="review-help-toggle"
          [attr.aria-expanded]="helpOpen()"
          aria-controls="review-help"
          (click)="helpOpen.set(!helpOpen())"
        >
          {{ 'metadata.review.help' | t }} (?)
        </button>
      </header>

      <p class="muted hints" data-testid="review-hints">
        @for (s of shortcuts; track s.key) {
          <span class="hint"
            ><kbd>{{ s.key }}</kbd> {{ s.label | t }}</span
          >
        }
      </p>

      @if (helpOpen()) {
        <div id="review-help" class="card card-pad stack" data-testid="review-help">
          <h2>{{ 'metadata.review.help.title' | t }}</h2>
          <dl class="keys">
            @for (s of shortcuts; track s.key) {
              <dt>
                <kbd>{{ s.key }}</kbd>
              </dt>
              <dd>{{ s.label | t }}</dd>
            }
          </dl>
          <p class="muted">{{ 'metadata.review.help.note' | t }}</p>
        </div>
      }

      <form class="row filters" (submit)="$event.preventDefault(); applyFilters()">
        <label class="field">
          <span>{{ 'metadata.review.filter.library' | t }}</span>
          <select
            data-testid="filter-library"
            [value]="libraryId() ?? ''"
            (change)="onLibrary($any($event.target).value)"
          >
            <option value="">{{ 'metadata.review.filter.allLibraries' | t }}</option>
            @for (l of libraries(); track l.id) {
              <option [value]="l.id" [selected]="libraryId() === l.id">{{ l.name }}</option>
            }
          </select>
        </label>
        <label class="field">
          <span>{{ 'metadata.review.filter.min' | t }}</span>
          <input
            type="number"
            min="0"
            max="100"
            data-testid="filter-min"
            [value]="minScore()"
            (input)="minScore.set($any($event.target).value)"
          />
        </label>
        <label class="field">
          <span>{{ 'metadata.review.filter.max' | t }}</span>
          <input
            type="number"
            min="0"
            max="100"
            data-testid="filter-max"
            [value]="maxScore()"
            (input)="maxScore.set($any($event.target).value)"
          />
        </label>
        <button type="submit" class="btn btn-secondary btn-sm" data-testid="filter-apply">
          {{ 'metadata.review.filter.apply' | t }}
        </button>
        @if (taskId(); as run) {
          <span class="chip" data-testid="filter-run">
            {{ 'metadata.review.filter.run' | t }}: {{ run.slice(0, 8) }}
            <button
              type="button"
              class="btn btn-ghost btn-sm"
              data-testid="filter-run-clear"
              [attr.aria-label]="'metadata.review.filter.runClear' | t"
              (click)="clearRun()"
            >
              ×
            </button>
          </span>
        }
      </form>

      <div class="card card-pad row bulk" data-testid="review-bulk">
        @if (!confirmingBulk()) {
          <label class="field">
            <span>{{ 'metadata.review.bulk.threshold' | t }}</span>
            <input
              type="number"
              min="0"
              max="100"
              data-testid="bulk-min"
              [value]="bulkMin()"
              (input)="bulkMin.set($any($event.target).value)"
            />
          </label>
          <button
            type="button"
            class="btn btn-primary btn-sm"
            data-testid="bulk-start"
            [disabled]="!bulkValid() || busy()"
            (click)="confirmingBulk.set(true)"
          >
            {{ 'metadata.review.bulk.button' | t: { n: bulkMin() } }}
          </button>
        } @else {
          <div class="banner banner-warning stack" role="alert" data-testid="bulk-confirm">
            <span>{{ bulkConfirmText() }}</span>
            <span class="row">
              <button
                type="button"
                class="btn btn-ghost btn-sm"
                data-testid="bulk-cancel"
                (click)="confirmingBulk.set(false)"
              >
                {{ 'metadata.review.bulk.cancel' | t }}
              </button>
              <button
                type="button"
                class="btn btn-primary btn-sm"
                data-testid="bulk-confirm-yes"
                [disabled]="busy()"
                (click)="runBulk()"
              >
                {{ 'metadata.review.bulk.confirm' | t }}
              </button>
            </span>
          </div>
        }
      </div>

      @if (notice(); as n) {
        <div class="banner banner-warning" role="alert" data-testid="review-notice">{{ n }}</div>
      }
      @if (loadError()) {
        <div class="banner banner-error" role="alert" data-testid="review-error">
          {{ 'metadata.review.error.load' | t }}
        </div>
      }

      <p class="sr-only" role="status" aria-live="polite" data-testid="review-live">
        {{ live() }}
      </p>

      @if (items().length === 0 && !loading() && !loadError()) {
        <p class="muted" data-testid="review-empty">{{ 'metadata.review.empty.list' | t }}</p>
      }

      <ul class="list" role="list" [attr.aria-busy]="loading()" data-testid="review-list">
        @for (p of items(); track p.id; let i = $index) {
          <li
            class="card card-pad stack item"
            [class.focused]="i === focus()"
            [attr.data-row-index]="i"
            [attr.data-testid]="'row-' + p.id"
            [attr.tabindex]="i === focus() ? 0 : -1"
            [attr.aria-current]="i === focus() ? 'true' : null"
            (focus)="focus.set(i)"
            (click)="focus.set(i)"
          >
            <div class="row top">
              <a class="title" [routerLink]="['/books', p.bookId]">{{ p.title }}</a>
              <span class="chip" data-testid="row-score">{{
                'metadata.review.score' | t: { n: p.matchScore }
              }}</span>
              <span class="muted">{{ p.provider }}</span>
              <span class="grow"></span>
              <button
                type="button"
                class="btn btn-ghost btn-sm"
                data-testid="row-toggle"
                [attr.aria-expanded]="isExpanded(p)"
                (click)="toggleExpand(p)"
              >
                {{ (isExpanded(p) ? 'metadata.review.hide' : 'metadata.review.show') | t }} (Space)
              </button>
              <button
                type="button"
                class="btn btn-primary btn-sm"
                data-testid="row-approve"
                [disabled]="busy()"
                (click)="approve(p)"
              >
                {{ 'metadata.review.approve' | t }} (a)
              </button>
              <button
                type="button"
                class="btn btn-danger btn-sm"
                data-testid="row-reject"
                [disabled]="busy()"
                (click)="reject(p)"
              >
                {{ 'metadata.review.reject' | t }} (r)
              </button>
            </div>
            <p class="muted summary">{{ fieldSummary(p) }}</p>
            @if (isExpanded(p)) {
              <app-proposal-diff
                [proposal]="p"
                [selected]="selectedFor(p)"
                [skipped]="resultFor(p)?.skipped ?? []"
                (toggled)="toggleField(p, $event)"
                (approveField)="approve(p, $event)"
              />
            } @else if (resultFor(p); as r) {
              @if (r.skipped.length) {
                <p class="skipline" data-testid="row-skips">{{ skipText(r) }}</p>
              }
            }
          </li>
        }
      </ul>

      @if (totalPages() > 1) {
        <nav class="row" [attr.aria-label]="'metadata.review.paging' | t">
          <button
            type="button"
            class="btn btn-ghost btn-sm"
            data-testid="page-prev"
            [disabled]="pageNo() === 0 || loading()"
            (click)="goTo(pageNo() - 1)"
          >
            {{ 'metadata.review.prevPage' | t }}
          </button>
          <span data-testid="page-label">{{
            'metadata.review.page' | t: { n: pageNo() + 1, total: totalPages() }
          }}</span>
          <button
            type="button"
            class="btn btn-ghost btn-sm"
            data-testid="page-next"
            [disabled]="pageNo() + 1 >= totalPages() || loading()"
            (click)="goTo(pageNo() + 1)"
          >
            {{ 'metadata.review.nextPage' | t }}
          </button>
        </nav>
      }

      @if (log().length) {
        <section class="stack" data-testid="review-log">
          <h2>{{ 'metadata.review.log' | t }}</h2>
          <ul class="log" role="list">
            @for (e of log(); track $index) {
              <li data-testid="log-entry">{{ e.text }}</li>
            }
          </ul>
        </section>
      }
    </section>
  `,
  styles: `
    .head,
    .filters,
    .top,
    .bulk {
      flex-wrap: wrap;
      gap: 12px;
      align-items: flex-end;
    }

    .top {
      align-items: center;
    }

    .grow {
      flex: 1;
    }

    .hints {
      display: flex;
      flex-wrap: wrap;
      gap: 4px 16px;
      margin: 0;
    }

    /* The global .hint colour (--ink-faint) is below 4.5:1 here (WCAG 1.4.3). */
    .hints .hint {
      color: var(--ink-muted);
    }

    kbd {
      padding: 0 6px;
      border: 1px solid var(--border);
      border-radius: 4px;
      font-family: var(--mono, monospace);
      font-size: 12px;
      color: var(--ink);
    }

    .keys {
      display: grid;
      grid-template-columns: auto 1fr;
      gap: 6px 16px;
      margin: 0;
    }

    .keys dd {
      margin: 0;
    }

    .field {
      display: grid;
      gap: 2px;
      font-size: 13px;
    }

    .field input {
      width: 90px;
    }

    .list,
    .log {
      display: grid;
      gap: 10px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    .item.focused {
      outline: 2px solid var(--accent);
      outline-offset: 1px;
    }

    .title {
      font-weight: 600;
    }

    .summary {
      margin: 0;
    }

    .skipline {
      margin: 0;
      color: var(--danger, #a12020);
      font-size: 13px;
    }
  `,
})
export class ReviewPage {
  private readonly proposals = inject(ProposalsService);
  private readonly librariesService = inject(LibrariesService);
  private readonly tasks = inject(TasksService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);
  private readonly i18n = inject(I18nService);
  private readonly injector = inject(Injector);
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef);
  private readonly destroyRef = inject(DestroyRef);

  protected readonly shortcuts = REVIEW_SHORTCUTS;

  readonly items = signal<Proposal[]>([]);
  readonly total = signal(0);
  readonly pageNo = signal(0);
  readonly loading = signal(false);
  readonly loadError = signal(false);
  readonly libraries = signal<Library[]>([]);
  readonly libraryId = signal<number | null>(null);
  readonly minScore = signal('');
  readonly maxScore = signal('');
  readonly taskId = signal<string | null>(null);

  readonly focus = signal(0);
  readonly expanded = signal<ReadonlySet<string>>(new Set());
  private readonly selections = signal<Record<string, ReadonlySet<string>>>({});
  private readonly results = signal<Record<string, ProposalApplyResult>>({});
  readonly log = signal<LogEntry[]>([]);
  readonly live = signal('');
  readonly notice = signal<string | null>(null);
  readonly helpOpen = signal(false);
  readonly busy = signal(false);

  readonly bulkMin = signal(String(DEFAULT_BULK_MIN));
  readonly confirmingBulk = signal(false);

  readonly totalPages = computed(() => Math.max(1, Math.ceil(this.total() / PAGE_SIZE)));
  readonly bulkValid = computed(() => {
    const n = Number(this.bulkMin());
    return this.bulkMin() !== '' && Number.isInteger(n) && n >= 0 && n <= 100;
  });
  readonly bulkConfirmText = computed(() => {
    const lib = this.libraries().find((l) => l.id === this.libraryId());
    return this.i18n.t(
      lib ? 'metadata.review.bulk.confirmTextLib' : 'metadata.review.bulk.confirmText',
      {
        n: this.bulkMin(),
        library: lib?.name ?? '',
      },
    );
  });

  private loadSeq = 0;

  constructor() {
    this.librariesService
      .list()
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({ next: (l) => this.libraries.set(l), error: () => undefined });

    this.route.queryParamMap.pipe(takeUntilDestroyed(this.destroyRef)).subscribe((params) => {
      this.taskId.set(params.get('taskId'));
      this.pageNo.set(0);
      this.load();
    });

    // A finished refresh run can add proposals: refetch on a terminal task-progress.
    this.tasks
      .events()
      .pipe(
        filter((t) => t.type === 'METADATA_REFRESH' && isTerminal(t.status)),
        takeUntilDestroyed(this.destroyRef),
      )
      .subscribe(() => this.load());
  }

  // ---- loading ----

  private query(): ProposalQuery {
    const q: ProposalQuery = {
      sort: 'matchScore',
      direction: 'desc',
      page: this.pageNo(),
      size: PAGE_SIZE,
    };
    const lib = this.libraryId();
    if (lib !== null) q.libraryId = lib;
    const task = this.taskId();
    if (task) q.taskId = task;
    if (this.minScore() !== '') q.minScore = Number(this.minScore());
    if (this.maxScore() !== '') q.maxScore = Number(this.maxScore());
    return q;
  }

  load(): void {
    const seq = ++this.loadSeq;
    this.loading.set(true);
    this.proposals.list(this.query()).subscribe({
      next: (page) => {
        if (seq !== this.loadSeq) return;
        this.loading.set(false);
        this.loadError.set(false);
        if (page.content.length === 0 && this.pageNo() > 0 && page.totalElements > 0) {
          this.pageNo.set(Math.max(0, Math.ceil(page.totalElements / PAGE_SIZE) - 1));
          this.load();
          return;
        }
        this.items.set(page.content);
        this.total.set(page.totalElements);
        this.focus.update((f) => Math.min(f, Math.max(0, page.content.length - 1)));
        this.focusRow();
      },
      error: () => {
        if (seq !== this.loadSeq) return;
        this.loading.set(false);
        this.loadError.set(true);
      },
    });
  }

  applyFilters(): void {
    this.pageNo.set(0);
    this.focus.set(0);
    this.load();
  }

  onLibrary(value: string): void {
    this.libraryId.set(value === '' ? null : Number(value));
    this.applyFilters();
  }

  clearRun(): void {
    void this.router.navigate([], { queryParams: { taskId: null }, queryParamsHandling: 'merge' });
  }

  goTo(page: number): void {
    this.pageNo.set(Math.max(0, page));
    this.focus.set(0);
    this.load();
  }

  // ---- row state ----

  isExpanded(p: Proposal): boolean {
    return this.expanded().has(p.id);
  }

  toggleExpand(p: Proposal): void {
    this.expanded.update((s) => {
      const next = new Set(s);
      if (!next.delete(p.id)) next.add(p.id);
      return next;
    });
  }

  selectedFor(p: Proposal): ReadonlySet<string> {
    return this.selections()[p.id] ?? new Set(p.fields.map((f) => f.field));
  }

  toggleField(p: Proposal, field: string): void {
    const next = new Set(this.selectedFor(p));
    if (!next.delete(field)) next.add(field);
    this.selections.update((s) => ({ ...s, [p.id]: next }));
  }

  resultFor(p: Proposal): ProposalApplyResult | undefined {
    return this.results()[p.id];
  }

  fieldSummary(p: Proposal): string {
    return p.fields
      .map((f) => {
        const key = `metadata.field.${f.field}`;
        const t = this.i18n.t(key);
        return t === key ? f.field : t;
      })
      .join(', ');
  }

  skipText(r: ProposalApplyResult): string {
    return r.skipped
      .map((s) => `${s.field}: ${this.i18n.t(`metadata.review.skip.${s.reason}`)}`)
      .join('; ');
  }

  // ---- actions ----

  /** Approves the whole proposal (ticked fields), or just `field`. */
  approve(p: Proposal, field?: string): void {
    if (this.busy()) return;
    const ticked = this.selectedFor(p);
    let item: { id: string; fields?: string[] };
    if (field !== undefined) {
      item = { id: p.id, fields: [field] };
    } else if (ticked.size === 0) {
      this.live.set(this.i18n.t('metadata.review.noneTicked'));
      return;
    } else if (ticked.size === p.fields.length) {
      item = { id: p.id };
    } else {
      item = { id: p.id, fields: [...ticked] };
    }
    this.busy.set(true);
    this.proposals.apply({ items: [item] }).subscribe({
      next: (res) => {
        this.busy.set(false);
        this.recordResults(res, [p]);
        this.load();
      },
      error: (e: unknown) => this.failed(e),
    });
  }

  reject(p: Proposal): void {
    if (this.busy()) return;
    this.busy.set(true);
    this.proposals.reject({ ids: [p.id] }).subscribe({
      next: () => {
        this.busy.set(false);
        const text = this.i18n.t('metadata.review.rejected', { title: p.title });
        this.live.set(text);
        this.log.update((l) => [{ id: p.id, text }, ...l]);
        this.load();
      },
      error: (e: unknown) => this.failed(e),
    });
  }

  runBulk(): void {
    if (!this.bulkValid() || this.busy()) return;
    this.busy.set(true);
    this.confirmingBulk.set(false);
    const lib = this.libraryId();
    this.proposals.applyAll(Number(this.bulkMin()), lib ?? undefined).subscribe({
      next: (res) => {
        this.busy.set(false);
        this.recordResults(res, this.items(), true);
        this.load();
      },
      error: (e: unknown) => this.failed(e),
    });
  }

  private failed(error: unknown): void {
    this.busy.set(false);
    const code = (error as { code?: string } | null)?.code;
    // A82: unknown or expired ids fail the whole request; refetch to drop them.
    this.notice.set(
      this.i18n.t(
        code === 'PROPOSAL_NOT_FOUND'
          ? 'metadata.review.error.notFound'
          : 'metadata.review.error.generic',
      ),
    );
    this.load();
  }

  private recordResults(
    res: ProposalApplyResponse,
    known: readonly Proposal[],
    bulk = false,
  ): void {
    this.notice.set(null);
    this.results.update((r) => {
      const next = { ...r };
      for (const x of res.results) {
        if (x.applied.length > 0 && x.skipped.length === 0) delete next[x.id];
        else next[x.id] = x;
      }
      return next;
    });
    const titles = new Map(known.map((p) => [p.id, p.title]));
    const entries = res.results.map((x) => {
      const title = titles.get(x.id) ?? `#${x.bookId}`;
      let text = this.i18n.t('metadata.review.result.applied', {
        title,
        fields: x.applied.join(', ') || '-',
      });
      if (x.skipped.length) {
        text += ' ' + this.i18n.t('metadata.review.result.skipped', { skips: this.skipText(x) });
      }
      return { id: x.id, text };
    });
    const applied = res.results.filter((x) => x.applied.length > 0).length;
    const skipped = res.results.length - applied;
    const summary = bulk
      ? this.i18n.t('metadata.review.result.bulk', {
          applied,
          skipped,
          remaining: res.remaining,
        })
      : (entries[0]?.text ?? '');
    this.live.set(summary);
    this.log.update((l) => [
      ...(bulk ? [{ id: 'bulk', text: summary }] : []),
      ...entries.slice(0, 50),
      ...l,
    ]);
  }

  // ---- keyboard ----

  @HostListener('document:keydown', ['$event'])
  onKeydown(event: KeyboardEvent): void {
    if (event.key === 'Escape' && this.helpOpen()) {
      this.helpOpen.set(false);
      return;
    }
    const action = actionForKey(event);
    if (!action) return;
    event.preventDefault();
    this.run(action);
  }

  run(action: ReviewAction): void {
    const items = this.items();
    const current = items[this.focus()];
    switch (action) {
      case 'next':
        this.move(1);
        break;
      case 'prev':
        this.move(-1);
        break;
      case 'approve':
        if (current) this.approve(current);
        break;
      case 'reject':
        if (current) this.reject(current);
        break;
      case 'toggle':
        if (current) this.toggleExpand(current);
        break;
      case 'help':
        this.helpOpen.update((v) => !v);
        break;
    }
  }

  private move(delta: number): void {
    const n = this.items().length;
    if (n === 0) return;
    this.focus.set(Math.min(n - 1, Math.max(0, this.focus() + delta)));
    this.focusRow();
  }

  /** Moves DOM focus to the current row, also after rows disappear. */
  private focusRow(): void {
    afterNextRender(
      () => {
        // Do not steal focus from a filter or button the user is working in.
        const active = document.activeElement;
        const root = this.host.nativeElement;
        if (
          active &&
          active !== document.body &&
          !root.querySelector('[data-testid="review-list"]')?.contains(active)
        ) {
          return;
        }
        root.querySelector<HTMLElement>(`[data-row-index="${this.focus()}"]`)?.focus();
      },
      { injector: this.injector },
    );
  }
}
