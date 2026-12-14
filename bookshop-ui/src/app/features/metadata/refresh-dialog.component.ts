import {
  ChangeDetectionStrategy,
  Component,
  DestroyRef,
  ElementRef,
  Injector,
  afterNextRender,
  computed,
  inject,
  input,
  output,
  signal,
  viewChild,
} from '@angular/core';
import { RouterLink } from '@angular/router';
import { Subscription } from 'rxjs';

import {
  REFRESH_OUTCOMES,
  RefreshMode,
  RefreshOutcome,
  RefreshRequest,
  RefreshSummary,
} from '../../core/api/metadata.types';
import { Task, isTerminal } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { ProposalsService } from '../../core/services/proposals.service';
import { TasksService } from '../../core/services/tasks.service';

/** Literal keys so the catalog-coverage spec can see them. */
const OUTCOME_KEYS: Record<RefreshOutcome, string> = {
  PENDING: 'metadata.refresh.outcome.PENDING',
  APPLIED: 'metadata.refresh.outcome.APPLIED',
  PROPOSED: 'metadata.refresh.outcome.PROPOSED',
  UNCHANGED: 'metadata.refresh.outcome.UNCHANGED',
  SKIPPED_LOCKED: 'metadata.refresh.outcome.SKIPPED_LOCKED',
  NO_MATCH: 'metadata.refresh.outcome.NO_MATCH',
  PROVIDER_UNAVAILABLE: 'metadata.refresh.outcome.PROVIDER_UNAVAILABLE',
  FAILED: 'metadata.refresh.outcome.FAILED',
};

const STATUS_KEYS: Record<string, string> = {
  QUEUED: 'metadata.refresh.status.QUEUED',
  RUNNING: 'metadata.refresh.status.RUNNING',
  COMPLETED: 'metadata.refresh.status.COMPLETED',
  FAILED: 'metadata.refresh.status.FAILED',
  CANCELLED: 'metadata.refresh.status.CANCELLED',
};

const ERROR_KEYS: Record<string, string> = {
  METADATA_REFRESH_ALREADY_RUNNING: 'metadata.refresh.error.METADATA_REFRESH_ALREADY_RUNNING',
  VALIDATION_FAILED: 'metadata.refresh.error.VALIDATION_FAILED',
  LIBRARY_NOT_FOUND: 'metadata.refresh.error.LIBRARY_NOT_FOUND',
  FORBIDDEN: 'metadata.refresh.error.FORBIDDEN',
};

const FOCUSABLE =
  'button:not([disabled]), input:not([disabled]), [href], [tabindex]:not([tabindex="-1"])';

/**
 * Refresh dialog (surface 6). Scope comes from the inputs: a non-empty
 * `bookIds` (the list selection, T044) wins over `libraryId` (whole library).
 * Mode, review (defaults per mode until the user touches it) and generate
 * missing covers are chosen here; OVERWRITE asks for a confirmation that
 * locked and manually edited fields are kept (A77). After the start the
 * dialog follows the task and announces progress politely.
 *
 * The host either shows the built-in trigger or hides it (`showTrigger`) and
 * calls `open()`. Nothing renders without `CAN_BULK_METADATA_REFRESH`.
 *
 * Modal: Tab is trapped, Escape closes, focus returns to the trigger.
 */
@Component({
  selector: 'app-refresh-dialog',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe, RouterLink],
  template: `
    @if (allowed()) {
      @if (showTrigger()) {
        <button
          #trigger
          type="button"
          class="btn btn-secondary btn-sm"
          data-testid="refresh-open"
          aria-haspopup="dialog"
          (click)="open()"
        >
          {{ 'metadata.refresh.open' | t }}
        </button>
      }

      @if (isOpen()) {
        <div class="scrim" (click)="onScrim($event)">
          <div
            #dialog
            class="card card-pad stack dialog"
            role="dialog"
            aria-modal="true"
            aria-labelledby="refresh-title"
            data-testid="refresh-dialog"
            (keydown)="onKeydown($event)"
          >
            <h2 id="refresh-title">{{ 'metadata.refresh.title' | t }}</h2>

            <p data-testid="refresh-scope">
              <strong>{{ 'metadata.refresh.scope' | t }}:</strong> {{ scopeLabel() }}
            </p>

            @if (!task()) {
              @if (confirming()) {
                <div class="banner banner-warning stack" role="alert" data-testid="refresh-confirm">
                  <strong>{{ 'metadata.refresh.confirm.title' | t }}</strong>
                  <span>{{ 'metadata.refresh.confirm.body' | t }}</span>
                </div>
              } @else {
                <fieldset class="stack fieldset">
                  <legend>{{ 'metadata.refresh.mode' | t }}</legend>
                  @for (m of modes; track m.value) {
                    <label class="choice">
                      <input
                        type="radio"
                        name="refresh-mode"
                        [attr.data-testid]="'mode-' + m.value"
                        [value]="m.value"
                        [checked]="mode() === m.value"
                        (change)="setMode(m.value)"
                      />
                      <span class="stack" style="gap: 0">
                        <span>{{ m.label | t }}</span>
                        <span class="muted small">{{ m.hint | t }}</span>
                      </span>
                    </label>
                  }
                </fieldset>

                <label class="choice">
                  <input
                    type="checkbox"
                    data-testid="refresh-review"
                    [checked]="review()"
                    (change)="setReview($any($event.target).checked)"
                  />
                  <span class="stack" style="gap: 0">
                    <span>{{ 'metadata.refresh.review' | t }}</span>
                    <span class="muted small">{{ 'metadata.refresh.review.hint' | t }}</span>
                  </span>
                </label>

                <label class="choice">
                  <input
                    type="checkbox"
                    data-testid="refresh-covers"
                    [checked]="covers()"
                    (change)="covers.set($any($event.target).checked)"
                  />
                  <span>{{ 'metadata.refresh.covers' | t }}</span>
                </label>
              }
            }

            <p class="sr-only" role="status" aria-live="polite" data-testid="refresh-live">
              {{ live() }}
            </p>

            @if (task(); as t) {
              <div class="stack" data-testid="refresh-progress">
                <span class="muted">{{ statusLabel() }} · {{ progressText() }}</span>
                <div
                  class="bar"
                  role="progressbar"
                  [attr.aria-valuenow]="percent()"
                  aria-valuemin="0"
                  aria-valuemax="100"
                  [attr.aria-label]="'metadata.refresh.title' | t"
                >
                  <span [style.width.%]="percent()"></span>
                </div>
              </div>

              @if (summary(); as s) {
                <section class="stack" data-testid="refresh-summary">
                  <h3>{{ 'metadata.refresh.summary' | t }}</h3>
                  <ul class="outcomes">
                    @for (o of outcomes(s); track o.key) {
                      <li [attr.data-testid]="'outcome-' + o.key">
                        {{ o.label | t }}: <strong>{{ o.count }}</strong>
                      </li>
                    }
                  </ul>
                </section>
              }

              <div class="row">
                <a
                  class="btn btn-ghost btn-sm"
                  data-testid="refresh-task-link"
                  routerLink="/tasks"
                  [fragment]="t.id"
                  (click)="close()"
                >
                  {{ 'metadata.refresh.link.task' | t }}
                </a>
                <a
                  class="btn btn-ghost btn-sm"
                  data-testid="refresh-review-link"
                  routerLink="/metadata/review"
                  [queryParams]="{ taskId: t.id }"
                  (click)="close()"
                >
                  {{ 'metadata.refresh.link.review' | t }}
                </a>
              </div>
            }

            <div
              class="banner banner-danger"
              role="alert"
              data-testid="refresh-error"
              [hidden]="!error()"
            >
              {{ error() }}
            </div>

            <div class="row" style="justify-content: flex-end">
              @if (confirming()) {
                <button
                  type="button"
                  class="btn btn-ghost"
                  data-testid="refresh-confirm-back"
                  [disabled]="starting()"
                  (click)="confirming.set(false)"
                >
                  {{ 'metadata.refresh.confirm.back' | t }}
                </button>
                <button
                  type="button"
                  class="btn btn-primary"
                  data-testid="refresh-confirm-yes"
                  [disabled]="starting()"
                  (click)="start()"
                >
                  {{ 'metadata.refresh.confirm.yes' | t }}
                </button>
              } @else {
                <button
                  type="button"
                  class="btn btn-ghost"
                  data-testid="refresh-close"
                  (click)="close()"
                >
                  {{ (task() ? 'metadata.refresh.close' : 'metadata.refresh.cancel') | t }}
                </button>
                @if (!task()) {
                  <button
                    type="button"
                    class="btn btn-primary"
                    data-testid="refresh-start"
                    [disabled]="!canStart()"
                    (click)="onStart()"
                  >
                    {{ (starting() ? 'metadata.refresh.starting' : 'metadata.refresh.start') | t }}
                  </button>
                }
              }
            </div>
          </div>
        </div>
      }
    }
  `,
  styles: `
    :host {
      display: contents;
    }

    .scrim {
      display: grid;
      position: fixed;
      z-index: 20;
      background: rgb(0 0 0 / 45%);
      inset: 0;
      padding: 24px;
      place-items: center;
    }

    .dialog {
      width: 100%;
      max-width: 520px;
      max-height: 100%;
      overflow: auto;
    }

    .fieldset {
      margin: 0;
      padding: 0;
      border: 0;
    }

    .choice {
      display: flex;
      gap: 10px;
      align-items: flex-start;
      cursor: pointer;
    }

    .small {
      font-size: 13px;
    }

    .outcomes {
      display: grid;
      gap: 2px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    .bar {
      overflow: hidden;
      height: 6px;
      border-radius: 999px;
      background: var(--surface-sunken);
    }

    .bar span {
      display: block;
      height: 100%;
      background: var(--accent);
      transition: width 0.3s ease;
    }
  `,
})
export class RefreshDialog {
  /** Selected books (T044). A non-empty list is the scope. */
  readonly bookIds = input<readonly number[]>([]);
  /** Whole-library scope, used when `bookIds` is empty. */
  readonly libraryId = input<number | null>(null);
  readonly libraryName = input<string>('');
  /** Hosts that open the dialog themselves (selection bar) hide the built-in button. */
  readonly showTrigger = input(true);

  /** The run was accepted (202). */
  readonly started = output<Task>();
  readonly closed = output<void>();

  private readonly auth = inject(AuthService);
  private readonly proposals = inject(ProposalsService);
  private readonly tasks = inject(TasksService);
  private readonly i18n = inject(I18nService);
  private readonly injector = inject(Injector);

  private readonly trigger = viewChild<ElementRef<HTMLButtonElement>>('trigger');
  private readonly dialog = viewChild<ElementRef<HTMLElement>>('dialog');

  private follow: Subscription | null = null;
  private opener: HTMLElement | null = null;

  protected readonly modes: { value: RefreshMode; label: string; hint: string }[] = [
    {
      value: 'FILL_GAPS',
      label: 'metadata.refresh.mode.FILL_GAPS',
      hint: 'metadata.refresh.mode.FILL_GAPS.hint',
    },
    {
      value: 'OVERWRITE',
      label: 'metadata.refresh.mode.OVERWRITE',
      hint: 'metadata.refresh.mode.OVERWRITE.hint',
    },
  ];

  readonly allowed = computed(() => this.auth.can('CAN_BULK_METADATA_REFRESH'));
  readonly isOpen = signal(false);
  readonly mode = signal<RefreshMode>('FILL_GAPS');
  readonly review = signal(false);
  readonly covers = signal(false);
  readonly confirming = signal(false);
  readonly starting = signal(false);
  readonly error = signal<string | null>(null);
  readonly live = signal('');
  readonly task = signal<Task | null>(null);
  readonly summary = signal<RefreshSummary | null>(null);
  private reviewTouched = false;

  readonly selectionCount = computed(() => this.bookIds().length);
  readonly hasScope = computed(() => this.selectionCount() > 0 || this.libraryId() !== null);

  readonly canStart = computed(() => this.hasScope() && !this.starting() && !this.task());

  readonly scopeLabel = computed(() => {
    if (this.selectionCount() > 0) {
      return this.i18n.t('metadata.refresh.scope.selection', { count: this.selectionCount() });
    }
    if (this.libraryId() === null) return this.i18n.t('metadata.refresh.scope.none');
    const name = this.libraryName();
    return name
      ? this.i18n.t('metadata.refresh.scope.library', { name })
      : this.i18n.t('metadata.refresh.scope.libraryUnnamed');
  });

  readonly percent = computed(() => {
    const t = this.task();
    if (!t) return 0;
    if (t.status === 'COMPLETED') return 100;
    const { processed, total } = t.progress;
    return total > 0 ? Math.min(100, Math.round((processed / total) * 100)) : 0;
  });

  readonly statusLabel = computed(() => {
    const t = this.task();
    return t ? this.i18n.t(STATUS_KEYS[t.status] ?? 'metadata.refresh.status.RUNNING') : '';
  });

  readonly progressText = computed(() => {
    const t = this.task();
    if (!t || t.progress.total <= 0) return this.i18n.t('metadata.refresh.progress.preparing');
    return this.i18n.t('metadata.refresh.progress', {
      processed: t.progress.processed,
      total: t.progress.total,
    });
  });

  constructor() {
    inject(DestroyRef).onDestroy(() => this.follow?.unsubscribe());
  }

  outcomes(summary: RefreshSummary): { key: RefreshOutcome; label: string; count: number }[] {
    return REFRESH_OUTCOMES.filter((key) => (summary.outcomes[key] ?? 0) > 0).map((key) => ({
      key,
      label: OUTCOME_KEYS[key],
      count: summary.outcomes[key],
    }));
  }

  /** Opens the dialog; no-op without the permission. Hosts without the built-in trigger call this. */
  open(): void {
    if (!this.allowed()) return;
    this.opener = this.trigger()?.nativeElement ?? (document.activeElement as HTMLElement | null);
    this.follow?.unsubscribe();
    this.mode.set('FILL_GAPS');
    this.reviewTouched = false;
    this.review.set(false);
    this.covers.set(false);
    this.confirming.set(false);
    this.starting.set(false);
    this.error.set(null);
    this.live.set('');
    this.task.set(null);
    this.summary.set(null);
    this.isOpen.set(true);
    this.focusAfterRender(() => this.firstFocusable());
  }

  close(): void {
    if (!this.isOpen()) return;
    this.isOpen.set(false);
    this.follow?.unsubscribe();
    this.follow = null;
    this.closed.emit();
    const opener = this.opener;
    this.focusAfterRender(() => opener);
  }

  setMode(mode: RefreshMode): void {
    this.mode.set(mode);
    // Review defaults per mode until the user chooses (contract: true for OVERWRITE).
    if (!this.reviewTouched) this.review.set(mode === 'OVERWRITE');
  }

  setReview(value: boolean): void {
    this.reviewTouched = true;
    this.review.set(value);
  }

  /** Start button: OVERWRITE goes through the confirmation first. */
  onStart(): void {
    if (!this.canStart()) return;
    if (this.mode() === 'OVERWRITE') {
      this.confirming.set(true);
      this.focusAfterRender(() =>
        this.dialog()?.nativeElement.querySelector<HTMLElement>(
          '[data-testid="refresh-confirm-yes"]',
        ),
      );
      return;
    }
    this.start();
  }

  start(): void {
    if (!this.canStart()) return;
    const ids = this.bookIds();
    const libraryId = this.libraryId();
    const request: RefreshRequest = {
      ...(ids.length > 0 ? { bookIds: [...ids] } : { libraryId: libraryId as number }),
      mode: this.mode(),
      review: this.review(),
      generateMissingCovers: this.covers(),
    };
    this.starting.set(true);
    this.error.set(null);
    this.proposals.startRefresh(request).subscribe({
      next: (task) => {
        this.starting.set(false);
        this.confirming.set(false);
        this.started.emit(task);
        this.live.set(this.i18n.t('metadata.refresh.started'));
        this.track(task);
        this.followTask(task);
        this.focusAfterRender(() => this.firstFocusable());
      },
      error: (error: unknown) => {
        this.starting.set(false);
        this.confirming.set(false);
        const code = (error as { code?: string } | null)?.code ?? '';
        this.error.set(this.i18n.t(ERROR_KEYS[code] ?? 'metadata.refresh.error.generic'));
      },
    });
  }

  private followTask(task: Task): void {
    if (isTerminal(task.status)) return;
    this.follow = this.tasks.poll(task.id).subscribe({
      next: (update) => this.track(update),
      error: () => undefined,
    });
  }

  private track(task: Task): void {
    this.task.set(task);
    if (!isTerminal(task.status)) {
      const { processed, total } = task.progress;
      if (total > 0) {
        this.live.set(this.i18n.t('metadata.refresh.progress', { processed, total }));
      }
      return;
    }
    const doneKey =
      task.status === 'COMPLETED'
        ? 'metadata.refresh.done'
        : task.status === 'CANCELLED'
          ? 'metadata.refresh.cancelled'
          : 'metadata.refresh.failed';
    this.live.set(this.i18n.t(doneKey));
    this.proposals.refreshSummary(task.id).subscribe({
      next: (summary) => this.summary.set(summary),
      error: () => undefined,
    });
  }

  onKeydown(event: KeyboardEvent): void {
    if (event.key === 'Escape') {
      event.preventDefault();
      event.stopPropagation();
      if (this.confirming()) this.confirming.set(false);
      else this.close();
    } else if (event.key === 'Tab') {
      this.trapTab(event);
    }
  }

  onScrim(event: MouseEvent): void {
    if (event.target === event.currentTarget && !this.starting()) this.close();
  }

  private focusables(): HTMLElement[] {
    const root = this.dialog()?.nativeElement;
    if (!root) return [];
    return [...root.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
      (el) =>
        !el.hidden &&
        el.getAttribute('aria-hidden') !== 'true' &&
        el.getAttribute('tabindex') !== '-1',
    );
  }

  private firstFocusable(): HTMLElement | undefined {
    return this.focusables()[0];
  }

  private trapTab(event: KeyboardEvent): void {
    const root = this.dialog()?.nativeElement;
    const items = this.focusables();
    if (!root || items.length === 0) return;
    const first = items[0];
    const last = items[items.length - 1];
    const active = document.activeElement;
    if (event.shiftKey && (active === first || !root.contains(active))) {
      event.preventDefault();
      last.focus();
    } else if (!event.shiftKey && (active === last || !root.contains(active))) {
      event.preventDefault();
      first.focus();
    }
  }

  private focusAfterRender(find: () => HTMLElement | null | undefined): void {
    afterNextRender(() => find()?.focus(), { injector: this.injector });
  }
}
