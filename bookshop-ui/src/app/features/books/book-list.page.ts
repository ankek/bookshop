import {
  ChangeDetectionStrategy,
  Component,
  DestroyRef,
  ElementRef,
  afterNextRender,
  computed,
  inject,
  signal,
  viewChild,
} from '@angular/core';
import { takeUntilDestroyed, toSignal } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Params, Router, RouterLink } from '@angular/router';
import { of } from 'rxjs';
import { catchError, filter, map, switchMap, tap } from 'rxjs/operators';

import { ApiError } from '../../core/api/api';
import {
  BOOK_SORT_FIELDS,
  Book,
  BookQuery,
  FileType,
  Page,
  ReadStatus,
  SUPPORTED_FORMATS,
} from '../../core/api/types';
import { LOW_CONFIDENCE_BELOW } from '../../core/api/metadata.types';
import { AuthService } from '../../core/auth/auth.service';
import { I18nService } from '../../core/i18n/i18n.service';
import { CopiesBadge } from './copies-badge.component';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { BooksService } from '../../core/services/books.service';
import { CoverService } from '../../core/services/cover.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { BookCover } from '../../shared/components/book-cover';
import { EmptyState } from '../../shared/components/empty-state';
import { ErrorBanner } from '../../shared/components/error-banner';
import { Paginator } from '../../shared/components/paginator';
import { BulkEditDialog } from '../metadata/bulk-edit-dialog.component';
import { RefreshDialog } from '../metadata/refresh-dialog.component';
import { SelectionBar } from '../metadata/selection-bar.component';
import { isEditableTarget } from '../metadata/review-shortcuts';

const DEFAULT_SIZE = 40;

/** The server is case-sensitive: lowercase is a 400 (A90, A110). */
export const READ_STATUSES: readonly ReadStatus[] = ['UNREAD', 'READING', 'READ'];

@Component({
  selector: 'app-book-list-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [
    RouterLink,
    BookCover,
    EmptyState,
    ErrorBanner,
    Paginator,
    TranslatePipe,
    SelectionBar,
    BulkEditDialog,
    RefreshDialog,
    CopiesBadge,
  ],
  host: { '(document:keydown)': 'onDocumentKey($event)' },
  template: `
    <section class="stack">
      <header class="stack" style="gap: 2px">
        <h1>{{ heading() }}</h1>
        <span class="muted">{{ subtitle() }}</span>
      </header>

      <div #sentinel class="sentinel" aria-hidden="true"></div>
      <div class="toolbar" [class.stuck]="stuck()" data-testid="books-toolbar">
        <div class="bar">
          <div class="bar-start">
            <label class="field">
              <span class="sr-only">{{ 'books.list.library' | t }}</span>
              <select
                [value]="libraryId() ?? ''"
                (change)="setParam('libraryId', $any($event.target).value)"
              >
                <option value="">{{ 'books.list.allLibraries' | t }}</option>
                @for (library of libraries(); track library.id) {
                  <option [value]="library.id">{{ library.name }}</option>
                }
              </select>
            </label>

            <label class="field">
              <span class="sr-only">{{ 'books.list.format' | t }}</span>
              <select
                [value]="format() ?? ''"
                (change)="setParam('format', $any($event.target).value)"
              >
                <option value="">{{ 'books.list.anyFormat' | t }}</option>
                @for (fmt of formats; track fmt) {
                  <option [value]="fmt">{{ fmt }}</option>
                }
              </select>
            </label>

            <div
              class="status-group segmented"
              role="group"
              [attr.aria-label]="'readstatus.group' | t"
            >
              @for (status of readStatuses; track status) {
                <button
                  type="button"
                  class="chip status-chip"
                  [class.on]="readStatus().includes(status)"
                  [attr.aria-pressed]="readStatus().includes(status)"
                  (click)="toggleReadStatus(status)"
                >
                  @if (readStatus().includes(status)) {
                    <span aria-hidden="true">✓ </span>
                  }
                  {{ 'readstatus.' + status | t }}
                </button>
              }
            </div>

            <div
              class="status-group"
              role="group"
              [attr.aria-label]="'metadata.confidence.filter' | t"
            >
              <button
                type="button"
                class="chip status-chip"
                data-testid="low-confidence-chip"
                [class.on]="lowConfidence()"
                [attr.aria-pressed]="lowConfidence()"
                (click)="toggleLowConfidence()"
              >
                @if (lowConfidence()) {
                  <span aria-hidden="true">✓ </span>
                }
                {{ 'metadata.confidence.low' | t }}
              </button>
            </div>
          </div>

          <div class="bar-end">
            @if (selectable() && page()?.empty === false) {
              <details
                class="shortcuts"
                data-testid="selection-hints"
                (keydown.escape)="closeShortcuts($event)"
              >
                <summary
                  class="btn btn-ghost btn-sm shortcuts-btn"
                  [attr.title]="'books.list.shortcuts' | t"
                >
                  <svg
                    viewBox="0 0 24 24"
                    width="18"
                    height="18"
                    aria-hidden="true"
                    focusable="false"
                  >
                    <rect
                      x="2.5"
                      y="6"
                      width="19"
                      height="12"
                      rx="2"
                      fill="none"
                      stroke="currentColor"
                      stroke-width="1.6"
                    />
                    <path
                      d="M6 10h.01M10 10h.01M14 10h.01M18 10h.01M7 14h10"
                      stroke="currentColor"
                      stroke-width="1.8"
                      stroke-linecap="round"
                    />
                  </svg>
                  <span class="sr-only">{{ 'books.list.shortcuts' | t }}</span>
                </summary>
                <p class="muted hints">
                  <span class="hint"><kbd>Space</kbd> {{ 'metadata.select.hint.toggle' | t }}</span>
                  <span class="hint"><kbd>Shift</kbd> {{ 'metadata.select.hint.range' | t }}</span>
                  <span class="hint"
                    ><kbd>Ctrl/Cmd+A</kbd> {{ 'metadata.select.hint.page' | t }}</span
                  >
                  <span class="hint"><kbd>Esc</kbd> {{ 'metadata.select.hint.clear' | t }}</span>
                </p>
              </details>
            }
            <label class="sort">
              <span class="sr-only">{{ 'books.list.sortBy' | t }}</span>
              <select [value]="sort()" (change)="setSort($any($event.target).value)">
                @for (option of sortOptions; track option.value) {
                  <option [value]="option.value">{{ option.labelKey | t }}</option>
                }
              </select>
            </label>

            <div class="toggle" role="group" [attr.aria-label]="'books.list.layout' | t">
              <button
                type="button"
                class="btn btn-sm"
                [class.on]="layout() === 'grid'"
                [attr.aria-pressed]="layout() === 'grid'"
                (click)="layout.set('grid')"
              >
                {{ 'books.list.grid' | t }}
              </button>
              <button
                type="button"
                class="btn btn-sm"
                [class.on]="layout() === 'list'"
                [attr.aria-pressed]="layout() === 'list'"
                (click)="layout.set('list')"
              >
                {{ 'books.list.list' | t }}
              </button>
            </div>
          </div>
        </div>

        @if (activeFilters().length) {
          <div class="active" role="group" [attr.aria-label]="'books.list.activeFilters' | t">
            @for (filter of activeFilters(); track filter.id) {
              <button
                type="button"
                class="chip chip-accent removable"
                [attr.aria-label]="'books.list.removeFilter' | t: { label: filter.label }"
                (click)="filter.remove()"
              >
                {{ filter.label }} <span aria-hidden="true">✕</span>
              </button>
            }
            <button type="button" class="btn btn-ghost btn-sm" (click)="clearFilters()">
              {{ 'books.list.clearFilters' | t }}
            </button>
          </div>
        }
      </div>

      <app-error-banner [error]="error()" />

      <p class="sr-only" role="status" aria-live="polite" data-testid="selection-live">
        {{ live() }}
      </p>

      @if (selectable() && selectedIds().length > 0) {
        <app-selection-bar
          [count]="selectedIds().length"
          [canBulkEdit]="canBulkEdit()"
          [canRefresh]="canRefresh()"
          (bulkEdit)="bulkDialog().open()"
          (refresh)="refreshDialog().open()"
          (clear)="clearSelection()"
        />
      }

      @if (page(); as result) {
        @if (result.empty) {
          <app-empty-state
            [heading]="
              hasFilters()
                ? ('books.list.empty.filtered.title' | t)
                : ('books.list.empty.none.title' | t)
            "
            [description]="
              hasFilters()
                ? ('books.list.empty.filtered.description' | t)
                : ('books.list.empty.none.description' | t)
            "
          >
            @if (hasFilters()) {
              <button class="btn btn-secondary" (click)="clearFilters()">
                {{ 'books.list.clearFilters' | t }}
              </button>
            } @else if (canManageLibrary()) {
              <a class="btn btn-primary" routerLink="/libraries">{{
                'books.list.setupLibrary' | t
              }}</a>
            }
          </app-empty-state>
        } @else if (layout() === 'grid') {
          <ul class="grid">
            @for (book of result.content; track book.id; let i = $index) {
              <li class="cell" [class.picked]="isSelected(book.id)">
                @if (selectable()) {
                  <input
                    type="checkbox"
                    class="pick pick-grid"
                    [attr.data-testid]="'select-' + book.id"
                    [attr.aria-label]="'metadata.select.row' | t: { title: book.metadata.title }"
                    [checked]="isSelected(book.id)"
                    (click)="onPick(i, $event)"
                  />
                }
                <a class="tile" [routerLink]="['/books', book.id]">
                  <app-book-cover [bookId]="book.id" [title]="book.metadata.title" />
                  <span class="title serif" [attr.title]="book.metadata.title">{{
                    book.metadata.title
                  }}</span>
                  <span class="author muted truncate">{{ authors(book) }}</span>
                  <span class="meta">
                    @if (book.readStatus === 'READING' || book.readStatus === 'READ') {
                      <span class="chip status-badge" data-testid="status-badge">
                        <span aria-hidden="true">{{ book.readStatus === 'READ' ? '✓' : '◐' }}</span>
                        {{ 'readstatus.' + book.readStatus | t }}
                      </span>
                    }
                    <app-copies-badge [count]="book.hiddenCopyCount" />
                  </span>
                </a>
              </li>
            }
          </ul>
        } @else {
          <div class="card">
            <table class="table">
              <thead>
                <tr>
                  @if (selectable()) {
                    <th class="pick-col">
                      <input
                        type="checkbox"
                        class="pick"
                        data-testid="select-page"
                        [attr.aria-label]="'metadata.select.page' | t"
                        [checked]="allOnPageSelected()"
                        [indeterminate]="someOnPageSelected()"
                        (change)="togglePage()"
                      />
                    </th>
                  }
                  <th>{{ 'books.list.col.title' | t }}</th>
                  <th>{{ 'books.list.col.author' | t }}</th>
                  <th>{{ 'books.list.col.series' | t }}</th>
                  <th>{{ 'books.list.col.formats' | t }}</th>
                </tr>
              </thead>
              <tbody>
                @for (book of result.content; track book.id; let i = $index) {
                  <tr
                    [attr.data-testid]="'row-' + book.id"
                    [class.picked]="isSelected(book.id)"
                    [attr.tabindex]="selectable() ? (i === focusedRow() ? 0 : -1) : null"
                    (focus)="focusedRow.set(i)"
                    (keydown)="onRowKey(i, $event)"
                  >
                    @if (selectable()) {
                      <td class="pick-col">
                        <input
                          type="checkbox"
                          class="pick"
                          [attr.data-testid]="'select-' + book.id"
                          [attr.aria-label]="
                            'metadata.select.row' | t: { title: book.metadata.title }
                          "
                          [checked]="isSelected(book.id)"
                          (click)="onPick(i, $event)"
                        />
                      </td>
                    }
                    <td>
                      <!-- Interpolation kept tight against the tags: the
                           template's own indentation would otherwise land in
                           the DOM as leading and trailing text nodes, and an
                           anchored selector on the title stops matching. -->
                      <a class="link-title" [routerLink]="['/books', book.id]">{{
                        book.metadata.title
                      }}</a>
                      <app-copies-badge [count]="book.hiddenCopyCount" />
                    </td>
                    <td class="muted">{{ authors(book) }}</td>
                    <td class="muted">{{ series(book) }}</td>
                    <td>
                      <span class="row" style="gap: 4px">
                        @for (file of book.files; track file.id) {
                          <span class="chip">{{ file.fileType }}</span>
                        }
                      </span>
                    </td>
                  </tr>
                }
              </tbody>
            </table>
          </div>
        }

        <app-paginator [page]="result" (go)="goToPage($event)" />
      } @else if (!error()) {
        <p class="muted">{{ 'books.list.loading' | t }}</p>
      }

      <app-bulk-edit-dialog #bulk [bookIds]="selectedIds()" (saved)="onBulkSaved($event)" />
      <app-refresh-dialog #refresh [bookIds]="selectedIds()" [showTrigger]="false" />
    </section>
  `,
  styles: `
    .sentinel {
      height: 0;
      margin: 0;
    }

    .toolbar {
      position: sticky;
      z-index: 5;
      top: 0;
      display: flex;
      flex-direction: column;
      gap: 8px;
      padding: 8px 0;
      background: var(--paper);
      border-bottom: 1px solid transparent;
      transition:
        border-color 0.15s ease,
        box-shadow 0.15s ease;
    }

    .toolbar.stuck {
      border-bottom-color: var(--border);
      box-shadow: 0 6px 8px -8px rgb(0 0 0 / 22%);
    }

    .bar {
      display: flex;
      flex-wrap: wrap;
      gap: 8px 12px;
      align-items: center;
    }

    .bar-start,
    .bar-end,
    .active {
      display: flex;
      flex-wrap: wrap;
      gap: 8px;
      align-items: center;
    }

    /* Filters grow/shrink on the left; Sort + view stay together on the right
       (one row from ~1100px, otherwise they wrap as a unit). */
    .bar-start {
      flex: 1 1 auto;
      min-width: 0;
    }

    .bar-end {
      flex: 0 0 auto;
      flex-wrap: nowrap;
      margin-inline-start: auto;
    }

    .bar-start select,
    .sort select {
      width: auto;
      min-width: 0;
      max-width: 100%;
      padding-block: 5px;
      font-size: 13px;
    }

    .bar .btn-sm {
      white-space: nowrap;
    }

    .removable {
      cursor: pointer;
    }

    .removable:focus-visible,
    .shortcuts summary:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }

    .shortcuts {
      position: relative;
    }

    .shortcuts .hints {
      inset-inline: auto 0;
    }

    .shortcuts:not([open]) .hints {
      display: none;
    }

    .shortcuts-btn {
      display: inline-flex;
      align-items: center;
      padding-inline: 6px;
    }

    @media (width < 640px) {
      .shortcuts {
        display: none;
      }
    }

    .shortcuts summary {
      cursor: pointer;
      list-style: none;
    }

    .shortcuts summary::-webkit-details-marker {
      display: none;
    }

    .shortcuts .hints {
      position: absolute;
      z-index: 6;
      top: calc(100% + 4px);
      flex-direction: column;
      width: max-content;
      max-width: min(320px, calc(100vw - 32px));
      padding: 10px 14px;
      border: 1px solid var(--border-strong);
      border-radius: var(--radius);
      background: var(--surface);
      box-shadow: var(--shadow-lifted);
    }

    .status-group {
      display: flex;
      flex-wrap: nowrap;
      gap: 4px;
      align-items: center;
    }

    /* Reading status: one joined segmented control. */
    .segmented {
      gap: 0;
    }

    .segmented .status-chip {
      border-radius: 0;
      margin-inline-start: -1px;
    }

    .segmented .status-chip:first-child {
      margin-inline-start: 0;
      border-start-start-radius: 999px;
      border-end-start-radius: 999px;
    }

    .segmented .status-chip:last-child {
      border-start-end-radius: 999px;
      border-end-end-radius: 999px;
    }

    .segmented .status-chip.on {
      position: relative;
    }

    .status-chip {
      padding-block: 4px;
      white-space: nowrap;
      cursor: pointer;
    }

    .status-chip:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }

    .status-chip.on {
      border-color: var(--accent);
      font-weight: 600;
    }

    .sort select {
      width: auto;
    }

    /* From 900px the bar is always one row: Sort + view stay put on the right
       while the filter group may wrap inside itself as a last resort. */
    @media (width >= 900px) {
      .bar {
        flex-wrap: nowrap;
        align-items: flex-start;
      }

      .bar-start {
        flex: 1 1 0;
      }

      .bar-start select {
        max-width: 112px;
      }

      .sort select {
        max-width: 124px;
      }
    }

    @media (width < 640px) {
      .bar-start,
      .bar-end {
        flex: 1 1 100%;
      }

      .bar-end {
        justify-content: space-between;
      }
    }

    .toggle {
      display: flex;
      overflow: hidden;
      border: 1px solid var(--border-strong);
      border-radius: var(--radius);
    }

    .toggle .btn {
      border: none;
      border-radius: 0;
      color: var(--ink-muted);
    }

    .toggle .btn.on {
      background: var(--surface-sunken);
      color: var(--ink);
    }

    .grid {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(140px, 1fr));
      gap: 22px 18px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    .tile {
      display: flex;
      flex-direction: column;
      gap: 3px;
    }

    .tile app-book-cover {
      box-shadow: var(--shadow);
      transition:
        transform 0.14s ease,
        box-shadow 0.14s ease;
    }

    .tile:hover app-book-cover {
      box-shadow: var(--shadow-lifted);
      transform: translateY(-2px);
    }

    .title {
      display: -webkit-box;
      overflow: hidden;
      min-height: 2.6em;
      margin-top: 6px;
      font-size: 14px;
      line-height: 1.3;
      -webkit-box-orient: vertical;
      -webkit-line-clamp: 2;
      line-clamp: 2;
    }

    .author {
      font-size: 12px;
    }

    .meta {
      display: flex;
      flex-wrap: wrap;
      gap: 4px;
      align-items: center;
      min-height: 26px;
    }

    .status-badge {
      border-color: var(--border-strong);
      color: var(--ink);
    }

    /* Calmer missing-cover placeholder: same ratio, smaller and lighter initials.
       No opacity: fading the tint drops the initials below 3:1 (axe, WCAG 1.4.3). */
    .tile ::ng-deep app-book-cover .fallback {
      font-size: clamp(16px, 20cqw, 30px);
      font-weight: 400;
    }

    .link-title {
      font-weight: 550;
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

    .pick {
      width: 18px;
      height: 18px;
      cursor: pointer;
    }

    .pick-col {
      width: 40px;
    }

    .cell {
      position: relative;
    }

    .pick-grid {
      position: absolute;
      z-index: 1;
      top: 6px;
      left: 6px;
      background: var(--surface);
    }

    tr.picked {
      background: var(--surface-sunken);
    }

    tr:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: -2px;
    }

    .cell.picked app-book-cover {
      outline: 3px solid var(--accent);
    }

    .link-title:hover {
      color: var(--accent);
    }
  `,
})
export class BookListPage {
  private readonly books = inject(BooksService);
  private readonly librariesService = inject(LibrariesService);
  private readonly auth = inject(AuthService);
  private readonly route = inject(ActivatedRoute);
  private readonly router = inject(Router);
  private readonly covers = inject(CoverService);
  private readonly i18n = inject(I18nService);
  private readonly destroyRef = inject(DestroyRef);

  /** True while the toolbar is pinned to the top of the scrolling container. */
  readonly stuck = signal(false);
  private readonly sentinel = viewChild<ElementRef<HTMLElement>>('sentinel');

  readonly formats = SUPPORTED_FORMATS;
  readonly sortOptions = [
    { value: 'title,asc', labelKey: 'books.list.sort.titleAsc' },
    { value: 'title,desc', labelKey: 'books.list.sort.titleDesc' },
    { value: 'addedAt,desc', labelKey: 'books.list.sort.added' },
    { value: 'seriesName,asc', labelKey: 'books.list.sort.series' },
    { value: 'pageCount,desc', labelKey: 'books.list.sort.longest' },
    { value: 'metadataMatchScore,asc', labelKey: 'books.list.sort.scoreAsc' },
    { value: 'metadataMatchScore,desc', labelKey: 'books.list.sort.scoreDesc' },
  ];

  readonly layout = signal<'grid' | 'list'>('grid');
  readonly error = signal<ApiError | null>(null);

  private readonly params = toSignal(this.route.queryParams, { initialValue: {} as Params });

  readonly libraries = toSignal(this.librariesService.list().pipe(catchError(() => of([]))), {
    initialValue: [],
  });

  readonly libraryId = computed(() => this.params()['libraryId'] ?? null);
  readonly format = computed(() => this.params()['format'] ?? null);
  readonly search = computed(() => this.params()['search'] ?? null);
  readonly sort = computed(() => this.params()['sort'] ?? 'title,asc');

  readonly lowConfidence = computed(
    () => parseMatchScoreMax(this.params()['matchScoreMax']) !== undefined,
  );

  readonly readStatuses = READ_STATUSES;
  readonly readStatus = computed(() => parseReadStatus(this.params()['readStatus']));

  readonly canManageLibrary = computed(() => this.auth.can('CAN_MANAGE_LIBRARY'));

  protected readonly bulkDialog = viewChild.required<BulkEditDialog>('bulk');
  protected readonly refreshDialog = viewChild.required<RefreshDialog>('refresh');

  // Multi-select (FR-039). The selection is page-scoped: it is cleared when the
  // query changes and only ever holds ids that are on the current page.
  readonly canBulkEdit = computed(() => this.auth.can('CAN_BULK_EDIT'));
  readonly canRefresh = computed(() => this.auth.can('CAN_BULK_METADATA_REFRESH'));
  readonly selectable = computed(() => this.canBulkEdit() || this.canRefresh());
  private readonly selection = signal<ReadonlySet<number>>(new Set());
  readonly live = signal('');
  readonly focusedRow = signal(0);
  private anchor: number | null = null;

  private readonly pageIds = computed(() => (this.page()?.content ?? []).map((b) => b.id));
  /** Selected ids in page order, limited to books still on the page. */
  readonly selectedIds = computed(() => {
    const picked = this.selection();
    return this.pageIds().filter((id) => picked.has(id));
  });
  readonly allOnPageSelected = computed(
    () => this.pageIds().length > 0 && this.selectedIds().length === this.pageIds().length,
  );
  readonly someOnPageSelected = computed(
    () => this.selectedIds().length > 0 && !this.allOnPageSelected(),
  );

  readonly page = toSignal<Page<Book> | null>(
    this.route.queryParams.pipe(
      tap(() => this.error.set(null)),
      switchMap((params) =>
        // Live (A120): the same query is refetched, debounced, on book events.
        this.books
          .watchList(toQuery(params), (error: ApiError) => this.error.set(error))
          .pipe(map((result) => result as Page<Book> | null)),
      ),
    ),
    { initialValue: null },
  );

  readonly heading = computed(() => {
    const params = this.params();
    if (params['search'])
      return this.i18n.t('books.list.heading.search', { query: String(params['search']) });
    if (params['author']) return params['author'] as string;
    if (params['series']) return params['series'] as string;
    const library = this.libraries().find((l) => String(l.id) === String(params['libraryId']));
    return library ? library.name : this.i18n.t('books.list.heading.all');
  });

  readonly subtitle = computed(() => {
    const result = this.page();
    if (!result) return ' ';
    return result.totalElements === 1
      ? this.i18n.t('books.list.count.one')
      : this.i18n.t('books.list.count.other', { n: result.totalElements });
  });

  /** Filters that arrive from a link rather than a control on this screen. */
  readonly chips = computed(() => {
    const params = this.params();
    const chips: { key: string; label: string }[] = [];
    if (params['author'])
      chips.push({
        key: 'author',
        label: this.i18n.t('books.list.chip.author', { value: String(params['author']) }),
      });
    if (params['series'])
      chips.push({
        key: 'series',
        label: this.i18n.t('books.list.chip.series', { value: String(params['series']) }),
      });
    if (params['category'])
      chips.push({
        key: 'category',
        label: this.i18n.t('books.list.chip.category', { value: String(params['category']) }),
      });
    if (params['search'])
      chips.push({
        key: 'search',
        label: this.i18n.t('books.list.chip.search', { value: String(params['search']) }),
      });
    return chips;
  });

  /** Every active filter as a removable chip, whether set by a control or a link. */
  readonly activeFilters = computed(() => {
    const filters: { id: string; label: string; remove: () => void }[] = this.chips().map((c) => ({
      id: c.key,
      label: c.label,
      remove: () => this.setParam(c.key, ''),
    }));
    const libraryId = this.libraryId();
    if (libraryId) {
      const library = this.libraries().find((l) => String(l.id) === String(libraryId));
      filters.push({
        id: 'libraryId',
        label: this.i18n.t('books.list.chip.library', {
          value: library?.name ?? String(libraryId),
        }),
        remove: () => this.setParam('libraryId', ''),
      });
    }
    const format = this.format();
    if (format)
      filters.push({
        id: 'format',
        label: this.i18n.t('books.list.chip.format', { value: String(format) }),
        remove: () => this.setParam('format', ''),
      });
    for (const status of this.readStatus())
      filters.push({
        id: `status-${status}`,
        label: this.i18n.t('books.list.chip.status', {
          value: this.i18n.t(`readstatus.${status}`),
        }),
        remove: () => this.toggleReadStatus(status),
      });
    if (this.lowConfidence())
      filters.push({
        id: 'matchScoreMax',
        label: this.i18n.t('metadata.confidence.low'),
        remove: () => this.toggleLowConfidence(),
      });
    return filters;
  });

  constructor() {
    // Subtle separator once the toolbar is pinned: a sentinel above it leaves the view.
    afterNextRender(() => {
      const el = this.sentinel()?.nativeElement;
      if (!el || typeof IntersectionObserver === 'undefined') return;
      const observer = new IntersectionObserver(([entry]) =>
        this.stuck.set(!!entry && !entry.isIntersecting),
      );
      observer.observe(el);
      this.destroyRef.onDestroy(() => observer.disconnect());
    });

    // A different query is a different page: start with an empty selection.
    this.route.queryParams.pipe(takeUntilDestroyed()).subscribe(() => this.resetSelection());

    // A replaced cover: drop the cached image so mounted tiles load the new one.
    this.books
      .events()
      .pipe(
        filter((e) => e.kind === 'cover'),
        takeUntilDestroyed(),
      )
      .subscribe((e) => e.ids.forEach((id) => this.covers.invalidate(id)));
  }

  /** Esc closes the open shortcuts popover (and only that) and returns focus to its button. */
  closeShortcuts(event: Event): void {
    const details = event.currentTarget as HTMLDetailsElement;
    if (!details.open) return;
    event.preventDefault();
    details.open = false;
    details.querySelector('summary')?.focus();
  }

  isSelected(id: number): boolean {
    return this.selection().has(id);
  }

  /** Checkbox click: plain toggles, Shift extends from the last toggled row. */
  onPick(index: number, event: MouseEvent): void {
    const ids = this.pageIds();
    const id = ids[index];
    if (id === undefined) return;
    const next = new Set(this.selection());
    const turnOn = !next.has(id);
    if (event.shiftKey && this.anchor !== null && this.anchor < ids.length) {
      const [from, to] = [Math.min(this.anchor, index), Math.max(this.anchor, index)];
      for (const rangeId of ids.slice(from, to + 1)) {
        if (turnOn) next.add(rangeId);
        else next.delete(rangeId);
      }
    } else if (turnOn) next.add(id);
    else next.delete(id);
    this.anchor = index;
    this.focusedRow.set(index);
    this.setSelection(next);
  }

  /** Header checkbox and Ctrl/Cmd+A: the whole current page, never "all matching". */
  selectPage(): void {
    this.setSelection(new Set(this.pageIds()));
  }

  togglePage(): void {
    if (this.allOnPageSelected()) this.clearSelection();
    else this.selectPage();
  }

  clearSelection(): void {
    this.anchor = null;
    this.setSelection(new Set());
  }

  /** Space toggles the focused row; arrows move between rows (roving tabindex). */
  onRowKey(index: number, event: KeyboardEvent): void {
    if (!this.selectable() || event.target !== event.currentTarget) return;
    if (event.key === ' ' && !event.ctrlKey && !event.metaKey && !event.altKey) {
      event.preventDefault();
      this.onPick(index, event as unknown as MouseEvent);
    } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      const row = event.currentTarget as HTMLElement;
      const sibling = (
        event.key === 'ArrowDown' ? row.nextElementSibling : row.previousElementSibling
      ) as HTMLElement | null;
      sibling?.focus();
    }
  }

  onDocumentKey(event: KeyboardEvent): void {
    if (!this.selectable() || event.defaultPrevented) return;
    const target = event.target;
    if (target instanceof Element && target.closest('[role="dialog"]')) return;
    // A checkbox is a control, not typing: Ctrl+A and Esc still work on it.
    const typing =
      isEditableTarget(target) &&
      !(target instanceof HTMLInputElement && target.type === 'checkbox');
    if (typing) return;
    if ((event.ctrlKey || event.metaKey) && !event.altKey && event.key.toLowerCase() === 'a') {
      if (this.pageIds().length === 0) return;
      event.preventDefault();
      this.selectPage();
    } else if (event.key === 'Escape' && !event.ctrlKey && !event.metaKey && !event.altKey) {
      if (this.selectedIds().length > 0) {
        event.preventDefault();
        this.clearSelection();
      }
    }
  }

  onBulkSaved(updated: number): void {
    this.clearSelection();
    this.live.set(
      updated > 0
        ? this.i18n.t('metadata.select.updated', { n: updated })
        : this.i18n.t('metadata.select.updated.none'),
    );
  }

  private resetSelection(): void {
    this.anchor = null;
    this.focusedRow.set(0);
    this.selection.set(new Set());
    this.live.set('');
  }

  private setSelection(next: ReadonlySet<number>): void {
    const before = this.selectedIds().length;
    this.selection.set(next);
    const count = [...next].filter((id) => this.pageIds().includes(id)).length;
    if (count > 0) this.live.set(this.i18n.t('metadata.select.announce', { n: count }));
    else if (before > 0) this.live.set(this.i18n.t('metadata.select.announce.none'));
  }

  hasFilters(): boolean {
    return (
      this.chips().length > 0 ||
      !!this.libraryId() ||
      !!this.format() ||
      this.readStatus().length > 0 ||
      this.lowConfidence()
    );
  }

  authors(book: Book): string {
    return book.metadata.authors.join(', ') || this.i18n.t('books.list.unknownAuthor');
  }

  series(book: Book): string {
    const { seriesName, seriesNumber } = book.metadata;
    if (!seriesName) return '—';
    return seriesNumber ? `${seriesName} #${seriesNumber}` : seriesName;
  }

  setParam(key: string, value: string): void {
    this.navigate({ [key]: value || null, page: null });
  }

  toggleLowConfidence(): void {
    this.navigate({
      matchScoreMax: this.lowConfidence() ? null : LOW_CONFIDENCE_BELOW - 1,
      page: null,
    });
  }

  toggleReadStatus(status: ReadStatus): void {
    const current = this.readStatus();
    const next = current.includes(status)
      ? current.filter((s) => s !== status)
      : READ_STATUSES.filter((s) => s === status || current.includes(s));
    this.navigate({ readStatus: next.length ? next : null, page: null });
  }

  setSort(value: string): void {
    this.navigate({ sort: value, page: null });
  }

  goToPage(page: number): void {
    this.navigate({ page: page || null });
  }

  clearFilters(): void {
    void this.router.navigate(['/books']);
  }

  private navigate(queryParams: Params): void {
    void this.router.navigate([], {
      relativeTo: this.route,
      queryParams,
      queryParamsHandling: 'merge',
    });
  }
}

/** The "Low confidence" filter is `LOW_CONFIDENCE_BELOW - 1` (59); any other value is dropped. */
export function parseMatchScoreMax(value: unknown): number | undefined {
  return String(value) === String(LOW_CONFIDENCE_BELOW - 1) ? LOW_CONFIDENCE_BELOW - 1 : undefined;
}

/** Keeps only exact, known, de-duplicated values; anything else is dropped. */
export function parseReadStatus(value: unknown): ReadStatus[] {
  const raw = Array.isArray(value) ? value : value === undefined || value === null ? [] : [value];
  return READ_STATUSES.filter((s) => raw.includes(s));
}

/**
 * Translates URL parameters into an API query.
 *
 * The URL is the state: a filtered view is a link someone can share or
 * bookmark, and the back button steps through filter changes.
 */
export function toQuery(params: Params): BookQuery {
  const list = (value: unknown): string[] | undefined => {
    if (value === undefined || value === null || value === '') return undefined;
    return Array.isArray(value) ? (value as string[]) : [String(value)];
  };

  const sort = typeof params['sort'] === 'string' ? params['sort'] : 'title,asc';
  const field = sort.split(',')[0];

  return {
    page: params['page'] ? Number(params['page']) : 0,
    size: params['size'] ? Number(params['size']) : DEFAULT_SIZE,
    // An unknown sort field is a 400 from the server (§4); keep the whitelist
    // on this side too so a hand-edited URL degrades instead of erroring.
    sort: (BOOK_SORT_FIELDS as readonly string[]).includes(field) ? sort : 'title,asc',
    libraryId: list(params['libraryId'])?.map(Number),
    author: list(params['author']),
    series: list(params['series']),
    category: list(params['category']),
    language: list(params['language']),
    format: list(params['format']) as FileType[] | undefined,
    readStatus: parseReadStatus(params['readStatus']).length
      ? parseReadStatus(params['readStatus'])
      : undefined,
    search: params['search'] || undefined,
    matchScoreMax: parseMatchScoreMax(params['matchScoreMax']),
  };
}
