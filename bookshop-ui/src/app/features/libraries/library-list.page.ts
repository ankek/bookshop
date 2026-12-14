import { DOCUMENT } from '@angular/common';
import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { RouterLink } from '@angular/router';
import { forkJoin, of } from 'rxjs';
import { catchError, debounceTime, filter, map, switchMap } from 'rxjs/operators';

import { ApiError } from '../../core/api/api';
import { Library, LibraryHealth, Task, isTerminal } from '../../core/api/types';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { I18nService } from '../../core/i18n/i18n.service';
import { AuthService } from '../../core/auth/auth.service';
import { PushService } from '../../core/push/push.service';
import { BOOK_REFETCH_DEBOUNCE_MS, BooksService } from '../../core/services/books.service';
import { CoverService } from '../../core/services/cover.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { TasksService } from '../../core/services/tasks.service';
import { displayPath } from '../../shared/path';
import { EmptyState } from '../../shared/components/empty-state';
import { ErrorBanner } from '../../shared/components/error-banner';
import { RefreshDialog } from '../metadata/refresh-dialog.component';
import { ArchivesHealthComponent } from './archives-health.component';
import { DuplicatesHealthComponent } from './duplicates-health.component';
import { isMassDisappearance, mechanismKey, reasonKey } from './watch-health';

interface Row {
  library: Library;
  health: LibraryHealth | null;
}

export type HealthStatus = 'ok' | 'attention' | 'problem' | 'unknown';

/** Why a library needs a look, most urgent first. `key`/`params` are the plain-language reason line. */
export interface Reason {
  kind: 'unreachable' | 'massDisappearance' | 'archives' | 'watchFallback' | 'duplicates';
  severity: 'problem' | 'attention';
  key: string;
  queueKey: string;
  params: Record<string, number>;
}

export interface CardRow extends Row {
  reasons: Reason[];
  /** The most urgent reason, or null when the library is healthy (or its health is unknown). */
  top: Reason | null;
  status: HealthStatus;
}

/** Derives the reasons a library needs attention from the health the page already loads. */
export function libraryReasons(health: LibraryHealth | null, canManage: boolean): Reason[] {
  if (!health) return [];
  const reasons: Reason[] = [];
  if (!health.reachable) {
    reasons.push({
      kind: 'unreachable',
      severity: 'problem',
      key: 'admin.libraries.status.unreachable',
      queueKey: 'admin.libraries.queue.unreachable',
      params: {},
    });
  }
  if (isMassDisappearance(health.watch)) {
    reasons.push({
      kind: 'massDisappearance',
      severity: 'problem',
      key: 'admin.libraries.status.massDisappearance',
      queueKey: 'admin.libraries.queue.massDisappearance',
      params: {},
    });
  }
  const unreadable = health.archives?.unreadable ?? 0;
  if (unreadable > 0) {
    const one = unreadable === 1;
    reasons.push({
      kind: 'archives',
      severity: 'attention',
      key: one ? 'admin.libraries.status.archivesOne' : 'admin.libraries.status.archives',
      queueKey: one ? 'admin.libraries.queue.archivesOne' : 'admin.libraries.queue.archives',
      params: { count: unreadable },
    });
  }
  if (health.watch?.fallbackReason && !isMassDisappearance(health.watch)) {
    reasons.push({
      kind: 'watchFallback',
      severity: 'attention',
      key: 'admin.libraries.status.watchFallback',
      queueKey: 'admin.libraries.queue.watchFallback',
      params: {},
    });
  }
  const groups = health.duplicates?.candidateGroups ?? 0;
  if (canManage && groups > 0) {
    const one = groups === 1;
    reasons.push({
      kind: 'duplicates',
      severity: 'attention',
      key: one ? 'duplicates.health.summaryOne' : 'duplicates.health.summary',
      queueKey: one ? 'admin.libraries.queue.duplicatesOne' : 'admin.libraries.queue.duplicates',
      params: { count: groups },
    });
  }
  return reasons;
}

@Component({
  selector: 'app-library-list-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [
    RouterLink,
    EmptyState,
    ErrorBanner,
    TranslatePipe,
    RefreshDialog,
    ArchivesHealthComponent,
    DuplicatesHealthComponent,
  ],
  template: `
    <section class="stack">
      <header class="spread">
        <div class="stack" style="gap: 2px">
          <h1>{{ 'admin.libraries.title' | t }}</h1>
          <span class="muted">{{ 'admin.libraries.subtitle' | t }}</span>
        </div>
        @if (canManage()) {
          <a class="btn btn-primary" routerLink="/libraries/new">{{ 'admin.libraries.add' | t }}</a>
        }
      </header>

      <app-error-banner [error]="error()" />

      @if (cards(); as list) {
        @if (list.length === 0) {
          <app-empty-state
            [heading]="'admin.libraries.empty.heading' | t"
            [description]="'admin.libraries.empty.description' | t"
          >
            @if (canManage()) {
              <a class="btn btn-primary" routerLink="/libraries/new">{{
                'admin.libraries.addFirst' | t
              }}</a>
            }
          </app-empty-state>
        } @else {
          @if (queue().length > 0) {
            <section class="queue card card-pad stack" data-testid="maintenance-queue">
              <h2 class="queue-title">{{ 'admin.libraries.queue.title' | t }}</h2>
              <ul class="queue-list">
                @for (item of queue(); track item.library.id + item.reason.kind) {
                  <li>
                    <span class="queue-icon" aria-hidden="true">{{
                      item.reason.severity === 'problem' ? '&#10005;' : '&#9888;'
                    }}</span>
                    @if (queueTarget(item.reason)) {
                      <a [routerLink]="queueLink(item)">{{
                        item.reason.queueKey
                          | t
                            : {
                                count: item.reason.params['count'] ?? 0,
                                library: item.library.name,
                              }
                      }}</a>
                    } @else {
                      <button type="button" class="link" (click)="showArchives(item.library.id)">
                        {{
                          item.reason.queueKey
                            | t
                              : {
                                  count: item.reason.params['count'] ?? 0,
                                  library: item.library.name,
                                }
                        }}
                      </button>
                    }
                  </li>
                }
              </ul>
            </section>
          }

          <ul class="cards">
            @for (row of list; track row.library.id) {
              <li
                class="card card-pad stack library-card"
                [id]="'library-card-' + row.library.id"
                [attr.data-health]="row.status"
              >
                <div class="spread">
                  <div class="stack" style="gap: 4px">
                    <h2>
                      <a [routerLink]="['/libraries', row.library.id]">{{ row.library.name }}</a>
                    </h2>
                    <span class="mono faint">
                      @for (path of row.library.paths; track path.id) {
                        <span class="path">{{ show(path.path) }}</span>
                      }
                    </span>
                  </div>

                  <div class="health" data-testid="library-health-status">
                    <span
                      class="status health-badge"
                      [class.status-ok]="row.status === 'ok'"
                      [class.status-running]="row.status === 'attention'"
                      [class.status-failed]="row.status === 'problem'"
                      [class.status-idle]="row.status === 'unknown'"
                    >
                      <span aria-hidden="true">{{ icon(row.status) }}</span>
                      {{ statusLabelKey(row.status) | t }}
                    </span>
                    <span class="health-reason">
                      @if (row.top; as top) {
                        {{ top.key | t: top.params }}
                        @if (row.reasons.length > 1) {
                          <span class="faint">+{{ row.reasons.length - 1 }}</span>
                        }
                      } @else if (row.health) {
                        {{ 'admin.libraries.status.ok' | t }}
                      } @else {
                        {{ 'admin.libraries.status.unknown' | t }}
                      }
                    </span>
                  </div>
                </div>

                <p class="stats" [attr.aria-label]="'admin.libraries.stats.label' | t">
                  <span class="chip">{{
                    'admin.libraries.stat.books' | t: { count: row.library.bookCount }
                  }}</span>
                  @if (row.health) {
                    <span class="chip">{{
                      'admin.libraries.stat.files' | t: { count: row.health.fileCount }
                    }}</span>
                    @if (formatList(row.health); as formats) {
                      <span class="chip">{{
                        'admin.libraries.stat.formats' | t: { list: formats }
                      }}</span>
                    }
                    <span class="chip">{{
                      (row.health.reachable
                        ? 'admin.libraries.stat.reachable'
                        : 'admin.libraries.stat.unreachable'
                      ) | t
                    }}</span>
                  }
                  <span class="chip">{{
                    'admin.libraries.stat.organization' | t: { mode: mode(row.library) }
                  }}</span>
                  @if (row.health?.watch; as w) {
                    <span class="chip">
                      {{ 'watch.health.chip' | t: { mechanism: (mechanismKey(w) | t) } }}
                    </span>
                  }
                </p>

                @if (row.health?.watch; as w) {
                  @if (reasonKey(w); as key) {
                    <div class="banner banner-warning stack" role="status">
                      @if (isMassDisappearance(w)) {
                        <strong>{{ 'watch.massDisappearance.title' | t }}</strong>
                      }
                      <span>{{ key | t: { reason: w.fallbackReason ?? '' } }}</span>
                      @if (isMassDisappearance(w)) {
                        <span>{{ 'watch.massDisappearance.action' | t }}</span>
                      }
                    </div>
                  }
                }

                @if (row.health && !row.health.reachable) {
                  <div class="banner banner-warning">
                    {{ 'admin.libraries.unreachable.warning' | t }}
                  </div>
                }

                @if (row.health) {
                  <app-duplicates-health
                    [duplicates]="row.health.duplicates"
                    [libraryId]="row.library.id"
                    [libraryName]="row.library.name"
                    [primary]="row.top?.kind === 'duplicates'"
                  />

                  <app-archives-health
                    [archives]="row.health.archives"
                    [enabled]="row.library.scanArchives"
                    [open]="archivesOpen()[row.library.id] ?? false"
                    (openChange)="setArchivesOpen(row.library.id, $event)"
                  />
                }

                @if (canManage() && row.top?.kind === 'archives') {
                  <div class="row">
                    <button
                      type="button"
                      class="btn btn-primary btn-sm"
                      data-testid="next-action"
                      (click)="showArchives(row.library.id)"
                    >
                      {{ 'admin.libraries.action.showArchives' | t }}
                    </button>
                  </div>
                }
                @if (canManage() && row.top?.kind === 'unreachable') {
                  <div class="row">
                    <a
                      class="btn btn-primary btn-sm"
                      data-testid="next-action"
                      [routerLink]="['/libraries', row.library.id]"
                    >
                      {{ 'admin.libraries.action.checkFolders' | t }}
                    </a>
                  </div>
                }

                @if (scanState()[row.library.id]; as task) {
                  <div class="scan">
                    <div class="spread">
                      <span class="muted">{{ scanLabel(task) }}</span>
                      <span class="mono faint truncate">{{ task.progress.currentFile }}</span>
                    </div>
                    <div class="bar" [attr.aria-valuenow]="percent(task)" role="progressbar">
                      <span [style.width.%]="percent(task)"></span>
                    </div>
                  </div>
                }

                @if (canManage() || canRefresh()) {
                  <div
                    class="row actions"
                    role="group"
                    [attr.aria-label]="'admin.libraries.actions.label' | t"
                  >
                    @if (canManage()) {
                      <button
                        class="btn btn-secondary btn-sm"
                        [disabled]="isScanning(row.library.id)"
                        (click)="scan(row.library)"
                      >
                        {{
                          (isScanning(row.library.id)
                            ? 'admin.libraries.scanning'
                            : 'admin.libraries.scanNow'
                          ) | t
                        }}
                      </button>
                    }
                    @if (canRefresh()) {
                      <app-refresh-dialog
                        [libraryId]="row.library.id"
                        [libraryName]="row.library.name"
                      />
                    }
                    @if (canManage()) {
                      <a
                        class="btn btn-secondary btn-sm"
                        routerLink="/books"
                        [queryParams]="{ libraryId: row.library.id }"
                      >
                        {{ 'admin.libraries.browse' | t }}
                      </a>
                      <a
                        class="btn btn-secondary btn-sm"
                        [routerLink]="['/libraries', row.library.id]"
                      >
                        {{ 'admin.libraries.settings' | t }}
                      </a>
                    }
                  </div>
                }
              </li>
            }
          </ul>
        }
      } @else if (!error()) {
        <p class="muted">{{ 'admin.common.loading' | t }}</p>
      }
    </section>
  `,
  styles: `
    .cards {
      display: grid;
      gap: 14px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    h2 a:hover {
      color: var(--accent);
    }

    .path + .path::before {
      content: ' · ';
    }

    .library-card {
      border-left: 4px solid var(--border-strong);
    }

    .library-card[data-health='ok'] {
      border-left-color: var(--success);
    }

    .library-card[data-health='attention'] {
      border-left-color: var(--warning);
    }

    .library-card[data-health='problem'] {
      border-left-color: var(--danger);
    }

    .health {
      display: flex;
      flex-wrap: wrap;
      gap: 8px;
      align-items: center;
      justify-content: flex-end;
    }

    .health-badge::before {
      display: none;
    }

    .health-reason {
      font-size: 13px;
      color: var(--ink);
    }

    .stats {
      display: flex;
      flex-wrap: wrap;
      gap: 2px 14px;
      margin: 0;
      font-size: 13px;
    }

    .stats .chip {
      padding: 0;
      border: 0;
      background: none;
      font-size: inherit;
    }

    .stats .chip + .chip::before {
      margin-right: 14px;
      color: var(--border-strong);
      content: '\\00b7';
    }

    .actions {
      flex-wrap: wrap;
    }

    .queue {
      gap: 8px;
    }

    .queue-title {
      font-size: 14px;
    }

    .queue-list {
      display: grid;
      gap: 6px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    .queue-list li {
      display: flex;
      gap: 8px;
      align-items: baseline;
    }

    .queue-list a,
    .queue-list .link {
      color: var(--accent);
      text-decoration: underline;
    }

    .link {
      padding: 0;
      border: 0;
      background: none;
      font: inherit;
      text-align: left;
      cursor: pointer;
    }

    .link:focus-visible,
    .queue-list a:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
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

    .scan {
      display: flex;
      flex-direction: column;
      gap: 6px;
    }
  `,
})
export class LibraryListPage {
  private readonly libraries = inject(LibrariesService);
  private readonly tasks = inject(TasksService);
  private readonly auth = inject(AuthService);
  private readonly covers = inject(CoverService);
  private readonly push = inject(PushService);
  private readonly books = inject(BooksService);
  private readonly i18n = inject(I18nService);
  private readonly doc = inject(DOCUMENT);
  /** Task ids followed by scan() via poll(); push events for these are not handled twice. */
  private readonly followed = new Set<string>();

  readonly error = signal<ApiError | null>(null);
  readonly rows = signal<Row[] | null>(null);
  readonly scanState = signal<Record<number, Task>>({});
  /** Archive-details disclosure per library; opened by the next-action button and the queue. */
  readonly archivesOpen = signal<Record<number, boolean>>({});

  readonly mechanismKey = mechanismKey;
  readonly reasonKey = reasonKey;
  readonly isMassDisappearance = isMassDisappearance;

  readonly canManage = computed(() => this.auth.can('CAN_MANAGE_LIBRARY'));
  readonly canRefresh = computed(() => this.auth.can('CAN_BULK_METADATA_REFRESH'));

  readonly cards = computed<CardRow[] | null>(() => {
    const rows = this.rows();
    const manage = this.canManage();
    return rows
      ? rows.map((row) => {
          const reasons = libraryReasons(row.health, manage);
          const top = reasons[0] ?? null;
          const status: HealthStatus = !row.health ? 'unknown' : (top?.severity ?? 'ok');
          return { ...row, reasons, top, status };
        })
      : null;
  });

  /** Reasons across all libraries, problems first, for the "Needs attention" list. */
  readonly queue = computed(() => {
    const items = (this.cards() ?? []).flatMap((row) =>
      row.reasons.map((reason) => ({ library: row.library, reason })),
    );
    return items.sort(
      (a, b) => Number(b.reason.severity === 'problem') - Number(a.reason.severity === 'problem'),
    );
  });

  constructor() {
    this.load();
    // Reconnected: anything that happened while the socket was down is missing.
    this.push.reconnected$.pipe(takeUntilDestroyed()).subscribe(() => this.load());
    // Watcher health changes (fallback, guard latch) replace the row's health in place.
    this.libraries
      .healthEvents()
      .pipe(takeUntilDestroyed())
      .subscribe((health) => this.onHealth(health));
    // Book counts change on watcher/scan adds and removals; reload, debounced (A120).
    this.books
      .events()
      .pipe(
        filter((e) => e.kind === 'add' || e.kind === 'remove'),
        debounceTime(BOOK_REFETCH_DEBOUNCE_MS),
        takeUntilDestroyed(),
      )
      .subscribe(() => this.load());
    // Scans started elsewhere (other session, schedule, watcher) show progress too.
    this.tasks
      .events()
      .pipe(takeUntilDestroyed())
      .subscribe((task) => this.onPushed(task));
  }

  private onHealth(health: LibraryHealth): void {
    this.rows.update((rows) =>
      rows
        ? rows.map((row) => (row.library.id === health.libraryId ? { ...row, health } : row))
        : rows,
    );
  }

  private onPushed(task: Task): void {
    const libraryId = task.libraryId;
    if (libraryId === null || this.followed.has(task.id)) return;
    const tracked = this.scanState()[libraryId];
    if (!tracked && isTerminal(task.status)) return;
    this.track(libraryId, task);
    if (tracked && task.status === 'COMPLETED') {
      this.covers.clear();
      this.load();
    }
  }

  private load(): void {
    this.libraries
      .list()
      .pipe(
        switchMap((libraries) =>
          libraries.length === 0
            ? of([] as Row[])
            : forkJoin(
                libraries.map((library) =>
                  this.libraries.health(library.id).pipe(
                    map((health) => ({ library, health }) as Row),
                    catchError(() => of({ library, health: null } as Row)),
                  ),
                ),
              ),
        ),
      )
      .subscribe({
        next: (rows) => this.rows.set(rows),
        error: (error: ApiError) => this.error.set(error),
      });
  }

  show(path: string): string {
    return displayPath(path);
  }

  mode(library: Library): string {
    return library.organizationMode.toLowerCase().replace(/_/g, ' ');
  }

  /** "EPUB 32, PDF 3"; empty when there are no files. */
  formatList(health: LibraryHealth): string {
    return Object.entries(health.filesByFormat)
      .map(([key, value]) => `${key} ${value}`)
      .join(', ');
  }

  icon(status: HealthStatus): string {
    return status === 'ok'
      ? '\u2713'
      : status === 'problem'
        ? '\u2715'
        : status === 'attention'
          ? '\u26A0'
          : '?';
  }

  statusLabelKey(status: HealthStatus): string {
    switch (status) {
      case 'ok':
        return 'admin.libraries.status.label.ok';
      case 'attention':
        return 'admin.libraries.status.label.attention';
      case 'problem':
        return 'admin.libraries.status.label.problem';
      default:
        return 'admin.libraries.status.label.unknown';
    }
  }

  /** Reasons that navigate; archive problems open the details in place instead. */
  queueTarget(reason: Reason): boolean {
    return reason.kind !== 'archives';
  }

  queueLink(item: { library: Library; reason: Reason }): unknown[] {
    return item.reason.kind === 'duplicates'
      ? ['/libraries', item.library.id, 'duplicates']
      : ['/libraries', item.library.id];
  }

  setArchivesOpen(libraryId: number, open: boolean): void {
    this.archivesOpen.update((state) => ({ ...state, [libraryId]: open }));
  }

  /** Opens the archive details of a library and brings its card into view. */
  showArchives(libraryId: number): void {
    this.setArchivesOpen(libraryId, true);
    this.doc.getElementById(`library-card-${libraryId}`)?.scrollIntoView?.({ block: 'nearest' });
  }

  isScanning(libraryId: number): boolean {
    const task = this.scanState()[libraryId];
    return !!task && (task.status === 'RUNNING' || task.status === 'QUEUED');
  }

  percent(task: Task): number {
    const { processed, total } = task.progress;
    return total > 0 ? Math.min(100, Math.round((processed / total) * 100)) : 0;
  }

  scanLabel(task: Task): string {
    if (task.status === 'FAILED') return task.error ?? this.i18n.t('admin.libraries.scan.failed');
    if (task.status === 'COMPLETED') {
      return this.i18n.t('admin.libraries.scan.done', { count: task.progress.processed });
    }
    if (task.status === 'CANCELLED') return this.i18n.t('admin.libraries.scan.cancelled');
    return this.i18n.t('admin.libraries.scan.progress', {
      processed: task.progress.processed,
      total: task.progress.total || '?',
    });
  }

  /**
   * Starts a scan and follows it to completion.
   *
   * A second scan of the same library answers 409 SCAN_ALREADY_RUNNING (§7.3);
   * the button is disabled while one is in flight, and the error surfaces if
   * one was started from another session.
   */
  scan(library: Library): void {
    this.error.set(null);
    this.libraries.scan(library.id).subscribe({
      next: (task) => {
        this.track(library.id, task);
        this.followed.add(task.id);
        this.tasks.poll(task.id).subscribe({
          next: (update) => {
            this.track(library.id, update);
            if (update.status === 'COMPLETED') {
              // Covers may have been replaced by the scan.
              this.covers.clear();
              this.load();
            }
          },
          error: (error: ApiError) => this.error.set(error),
        });
      },
      error: (error: ApiError) => this.error.set(error),
    });
  }

  private track(libraryId: number, task: Task): void {
    this.scanState.update((state) => ({ ...state, [libraryId]: task }));
  }
}
