import {
  ChangeDetectionStrategy,
  ChangeDetectorRef,
  Component,
  ElementRef,
  Injector,
  afterEveryRender,
  afterNextRender,
  computed,
  inject,
  input,
  linkedSignal,
  signal,
  viewChild,
} from '@angular/core';
import { takeUntilDestroyed, toObservable, toSignal } from '@angular/core/rxjs-interop';
import { Router, RouterLink } from '@angular/router';
import { of } from 'rxjs';
import { catchError, map, switchMap } from 'rxjs/operators';

import { ApiError } from '../../core/api/api';
import { CoverUpdated } from '../../core/api/metadata.types';
import { isArchiveEntryNotDeletable } from '../../core/api/archives.types';
import { Book, BookFile } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { CoverService } from '../../core/services/cover.service';
import { BooksService } from '../../core/services/books.service';
import { DownloadService } from '../../core/services/download.service';
import { BookCover } from '../../shared/components/book-cover';
import { ErrorBanner } from '../../shared/components/error-banner';
import { ReadStatusControl } from '../../shared/components/read-status-control';
import { ConfidenceBadge } from '../metadata/confidence-badge.component';
import { CoverActions } from '../metadata/cover-actions.component';
import { FetchDialog } from '../metadata/fetch-dialog.component';
import { MetadataEdit } from '../metadata/metadata-edit.component';
import { CopiesBadge } from './copies-badge.component';
import { CopyChange, OtherCopies } from './other-copies.component';
import { BytesPipe } from '../../shared/pipes/bytes.pipe';

/** Jan 1 at midnight UTC is how year-only publication data arrives. */
const YEAR_ONLY = /-01-01T00:00:00(?:\.0+)?Z$/;

function formatPublished(iso: string, locale: string): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return iso;
  if (YEAR_ONLY.test(iso) || /^\d{4}$/.test(iso)) {
    return String(date.getUTCFullYear());
  }
  return new Intl.DateTimeFormat(locale, { dateStyle: 'long', timeZone: 'UTC' }).format(date);
}

function languageName(code: string, locale: string): string {
  try {
    return new Intl.DisplayNames([locale], { type: 'language' }).of(code) ?? code;
  } catch {
    return code;
  }
}

function relativeTime(date: Date, locale: string): string {
  const seconds = Math.round((date.getTime() - Date.now()) / 1000);
  const rtf = new Intl.RelativeTimeFormat(locale, { numeric: 'auto' });
  const units: [Intl.RelativeTimeFormatUnit, number][] = [
    ['year', 31_536_000],
    ['month', 2_592_000],
    ['week', 604_800],
    ['day', 86_400],
    ['hour', 3_600],
    ['minute', 60],
  ];
  for (const [unit, size] of units) {
    if (Math.abs(seconds) >= size) return rtf.format(Math.round(seconds / size), unit);
  }
  return rtf.format(0, 'second');
}

@Component({
  selector: 'app-book-detail-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  host: { '(document:click)': 'onDocumentClick($event)' },
  imports: [
    RouterLink,
    BookCover,
    ErrorBanner,
    BytesPipe,
    TranslatePipe,
    ReadStatusControl,
    MetadataEdit,
    CoverActions,
    FetchDialog,
    ConfidenceBadge,
    CopiesBadge,
    OtherCopies,
  ],
  template: `
    <app-error-banner [error]="error()" />

    @if (book(); as b) {
      <article class="detail">
        <p class="sr-only" role="status" aria-live="polite">{{ status() }}</p>
        <aside class="stack rail">
          <app-book-cover [bookId]="b.id" [title]="b.metadata.title" />

          <section class="stack hub" role="group" [attr.aria-label]="'books.detail.hub' | t">
            @if (canDownload()) {
              @if (b.files.length > 1) {
                <label class="stack" style="gap: 4px">
                  <span class="hub-label">{{ 'books.detail.col.format' | t }}</span>
                  <select
                    class="select"
                    data-testid="format-picker"
                    [value]="selectedFileId(b)"
                    (change)="pickedFile.set(+$any($event.target).value)"
                  >
                    @for (file of b.files; track file.id) {
                      <option [value]="file.id" [selected]="file.id === selectedFileId(b)">
                        {{ file.fileType }} · {{ file.sizeBytes | bytes
                        }}{{ file.primary ? ' · ' + ('books.detail.primary' | t) : '' }}
                      </option>
                    }
                  </select>
                </label>
              }
              <button
                class="btn btn-primary hub-download"
                [disabled]="downloading()"
                (click)="downloadSelected(b)"
              >
                {{ downloading() ? ('books.detail.preparing' | t) : ('books.detail.download' | t) }}
              </button>
            }
            <app-read-status-control
              [bookId]="b.id"
              [status]="b.readStatus"
              (failed)="error.set($event)"
            />
          </section>

          @if (canEditMetadata() || canDelete()) {
            <section class="manage">
              <button
                #manageBtn
                type="button"
                class="btn btn-secondary btn-sm manage-btn"
                data-testid="manage-trigger"
                aria-haspopup="menu"
                [attr.aria-expanded]="menuOpen()"
                aria-controls="manage-menu"
                (click)="toggleMenu()"
                (keydown)="onButtonKeydown($event)"
              >
                {{ 'books.detail.manage' | t }}
                <span class="caret" aria-hidden="true">▾</span>
              </button>
              @if (menuOpen()) {
                <div
                  #menuPanel
                  id="manage-menu"
                  class="menu"
                  role="menu"
                  [attr.aria-label]="'books.detail.manage' | t"
                  data-testid="manage-menu"
                  (keydown)="onMenuKeydown($event)"
                >
                  @if (canEditMetadata() && !editing()) {
                    <button
                      type="button"
                      role="menuitem"
                      tabindex="-1"
                      class="menu-item"
                      data-testid="edit-metadata"
                      (click)="choose('edit')"
                    >
                      {{ 'metadata.edit.open' | t }}
                    </button>
                  }
                  @if (canEditMetadata()) {
                    <button
                      type="button"
                      role="menuitem"
                      tabindex="-1"
                      class="menu-item"
                      data-testid="cover-open"
                      aria-haspopup="dialog"
                      (click)="choose('cover')"
                    >
                      {{ 'metadata.cover.open' | t }}
                    </button>
                    <button
                      type="button"
                      role="menuitem"
                      tabindex="-1"
                      class="menu-item"
                      data-testid="fetch-open"
                      aria-haspopup="dialog"
                      (click)="choose('fetch')"
                    >
                      {{ 'metadata.fetch.open' | t }}
                    </button>
                  }
                  @if (canEditMetadata() && canDelete()) {
                    <div class="menu-sep" role="separator"></div>
                  }
                  @if (canDelete()) {
                    <button
                      type="button"
                      role="menuitem"
                      tabindex="-1"
                      class="menu-item danger"
                      data-testid="delete-open"
                      (click)="choose('delete')"
                    >
                      {{ 'books.detail.delete' | t }}
                    </button>
                  }
                </div>
              }
              @if (canEditMetadata()) {
                <!--
                  The cover and fetch dialogs own their trigger buttons; the menu
                  items click those (kept out of the tab order and the a11y tree)
                  and focus the dialogs hand back to them lands on Manage instead.
                -->
                <div class="hosts" (focusin)="onHostFocus($event)">
                  <app-cover-actions [bookId]="b.id" (changed)="onCoverChanged($event)" />
                  <app-fetch-dialog
                    [book]="b"
                    (applied)="onFetchApplied($event)"
                    (coverApplied)="onProviderCover($event.result, $event.provider)"
                  />
                </div>
              }
            </section>
          }
        </aside>

        <div class="stack" style="gap: 20px">
          @if (editing()) {
            <app-metadata-edit [book]="b" (saved)="onSaved($event)" (closed)="stopEditing()" />
          } @else {
            <header class="stack" style="gap: 6px">
              <h1 class="serif">{{ b.metadata.title }}</h1>
              @if (b.metadata.subtitle) {
                <p class="subtitle muted serif">{{ b.metadata.subtitle }}</p>
              }
              @if (b.metadata.authors.length || b.metadata.seriesName) {
                <p class="row" style="flex-wrap: wrap; gap: 6px">
                  @for (author of b.metadata.authors; track author) {
                    <a
                      class="chip chip-accent"
                      [routerLink]="['/books']"
                      [queryParams]="{ author }"
                    >
                      {{ author }}
                    </a>
                  }
                  @if (b.metadata.seriesName; as seriesName) {
                    <a
                      class="chip"
                      [routerLink]="['/books']"
                      [queryParams]="{ series: seriesName, sort: 'seriesNumber,asc' }"
                    >
                      {{ seriesName
                      }}{{ b.metadata.seriesNumber ? ' #' + b.metadata.seriesNumber : '' }}
                    </a>
                  }
                </p>
              }
              <app-copies-badge [count]="b.hiddenCopyCount" />
              @if (b.metadata.metadataMatchScore !== null) {
                <app-confidence-badge [score]="b.metadata.metadataMatchScore" />
              }
              @if (jacket(); as j) {
                <p class="jacket muted">
                  {{ j.published }}
                  @if (j.published && j.added) {
                    <span aria-hidden="true"> · </span>
                  }
                  @if (j.added; as added) {
                    <time [attr.datetime]="b.addedAt" [title]="j.addedAbsolute">{{ added }}</time>
                  }
                </p>
              }
            </header>

            @if (b.deleted) {
              <div class="banner banner-warning">
                {{ 'books.detail.missing' | t }}
              </div>
            }

            @if (b.metadata.description; as description) {
              <p class="description">{{ description }}</p>
            }

            @if (jacket(); as j) {
              @if (j.facts.length) {
                <dl class="facts">
                  @for (fact of j.facts; track fact.label) {
                    <div>
                      <dt>{{ fact.label }}</dt>
                      <dd>{{ fact.value }}</dd>
                    </div>
                  }
                </dl>
              }
              @if (b.metadata.categories.length) {
                <ul class="chips" [attr.aria-label]="'books.detail.fact.categories' | t">
                  @for (c of b.metadata.categories; track c) {
                    <li class="chip">{{ c }}</li>
                  }
                </ul>
              }
              @if (b.metadata.tags.length) {
                <ul class="chips" [attr.aria-label]="'books.detail.fact.tags' | t">
                  @for (tag of b.metadata.tags; track tag) {
                    <li class="chip">#{{ tag }}</li>
                  }
                </ul>
              }
            }
          }

          <app-other-copies
            [bookId]="b.id"
            [libraryId]="b.libraryId"
            [count]="b.hiddenCopyCount"
            (changed)="onCopiesChanged(b.id, $event)"
          />

          <section class="stack" style="gap: 8px">
            <h2>{{ 'books.detail.files' | t }}</h2>
            <div class="card files-scroll">
              <table class="table">
                <thead>
                  <tr>
                    <th>{{ 'books.detail.col.name' | t }}</th>
                    <th>{{ 'books.detail.col.format' | t }}</th>
                    <th>{{ 'books.detail.col.size' | t }}</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  @for (file of b.files; track file.id) {
                    <tr>
                      <td>
                        <span class="stack" style="gap: 2px">
                          <span class="file-name">
                            {{ file.fileName }}
                            @if (file.primary) {
                              <span class="chip">{{ 'books.detail.primary' | t }}</span>
                            }
                            <!-- The page lists every file, so each protected file gets its own badge.
                                 Plain text (not colour alone), non-interactive; the description is
                                 visually hidden text tied in via aria-describedby. -->
                            @if (file.drmProtected) {
                              <span
                                class="chip chip-drm"
                                data-testid="drm-badge"
                                [attr.aria-describedby]="'drm-desc-' + file.id"
                                >{{ 'formats.drm.badge' | t }}</span
                              >
                              <span class="sr-only" [id]="'drm-desc-' + file.id">{{
                                'formats.drm.description' | t
                              }}</span>
                            }
                            <!-- ZIP entry: icon plus text (never colour alone). Focusable so the full
                                 entry path is reachable by keyboard; hover shows it via title. -->
                            @if (file.archiveEntryPath; as entryPath) {
                              <span
                                class="chip"
                                data-testid="archive-badge"
                                tabindex="0"
                                [title]="entryPath"
                                [attr.aria-describedby]="'archive-desc-' + file.id"
                              >
                                <svg
                                  aria-hidden="true"
                                  width="12"
                                  height="12"
                                  viewBox="0 0 16 16"
                                  fill="none"
                                  stroke="currentColor"
                                  stroke-width="1.5"
                                >
                                  <rect x="2.5" y="2.5" width="11" height="11" rx="1.5" />
                                  <path d="M8 2.5v7M6.5 4h1.5M8 5.5h1.5M6.5 7h1.5" />
                                </svg>
                                {{
                                  'archives.detail.badge' | t: { archive: archiveName(file) }
                                }}</span
                              >
                              <span class="sr-only" [id]="'archive-desc-' + file.id">{{
                                'archives.detail.description'
                                  | t: { archive: archiveName(file), path: entryPath }
                              }}</span>
                            }
                          </span>
                          <span class="mono faint path">{{ file.fileSubPath }}</span>
                        </span>
                      </td>
                      <td>
                        <span class="chip">{{ file.fileType }}</span>
                      </td>
                      <td>{{ file.sizeBytes | bytes }}</td>
                      <td style="text-align: right">
                        @if (canDownload()) {
                          <button
                            class="btn btn-secondary btn-sm"
                            [attr.aria-label]="
                              'books.detail.downloadFile' | t: { name: file.fileName }
                            "
                            (click)="downloadFile(b, file)"
                          >
                            {{ 'books.detail.download' | t }}
                          </button>
                        }
                      </td>
                    </tr>
                  } @empty {
                    <tr>
                      <td colspan="4" class="muted">{{ 'books.detail.noFiles' | t }}</td>
                    </tr>
                  }
                </tbody>
              </table>
            </div>
          </section>
        </div>
      </article>

      @if (confirming()) {
        <div class="scrim" role="dialog" aria-modal="true" aria-labelledby="delete-title">
          <div class="card card-pad stack dialog">
            <h2 id="delete-title">
              {{ 'books.detail.confirm.title' | t: { title: b.metadata.title } }}
            </h2>
            <p class="muted">
              {{ 'books.detail.confirm.text' | t }}
            </p>

            <label class="checkbox">
              <input
                type="checkbox"
                data-testid="delete-files"
                [checked]="deleteFiles()"
                [disabled]="archiveBlocked()"
                [attr.aria-describedby]="archiveBlocked() ? 'delete-archive-note' : null"
                (change)="deleteFiles.set($any($event.target).checked)"
              />
              <span>
                <strong>{{ 'books.detail.confirm.files' | t }}</strong>
                <span class="hint">
                  {{ 'books.detail.confirm.hint' | t }}
                </span>
              </span>
            </label>

            @if (archiveBlocked()) {
              <p class="muted" id="delete-archive-note" data-testid="delete-archive-note">
                {{ 'archives.delete.explanation' | t }}
              </p>
            }

            <div class="row" style="justify-content: flex-end">
              <button class="btn btn-secondary" (click)="cancelDelete()">
                {{ 'books.detail.cancel' | t }}
              </button>
              <button class="btn btn-danger" [disabled]="deleting()" (click)="remove(b)">
                {{
                  deleteFiles()
                    ? ('books.detail.confirm.deleteBoth' | t)
                    : ('books.detail.delete' | t)
                }}
              </button>
            </div>
          </div>
        </div>
      }
    } @else if (!error()) {
      <p class="muted">{{ 'books.detail.loading' | t }}</p>
    }
  `,
  styles: `
    .detail {
      display: grid;
      grid-template-columns: 220px minmax(0, 1fr);
      gap: 32px;
      align-items: start;
      max-width: 1040px;
    }

    .detail > *,
    .detail .stack,
    .detail .row {
      min-width: 0;
    }

    h1,
    .subtitle,
    .jacket,
    .description,
    .chip {
      overflow-wrap: anywhere;
    }

    .chip {
      max-width: 100%;
      white-space: normal;
    }

    aside app-book-cover {
      box-shadow: var(--shadow-lifted);
    }

    h1 {
      font-size: 27px;
      font-weight: 600;
    }

    .subtitle {
      margin: 0;
      font-size: 17px;
    }

    .description {
      margin: 0;
      max-width: 72ch;
      white-space: pre-line;
    }

    .rail {
      gap: 20px;
    }

    .hub {
      gap: 10px;
    }

    .hub-download {
      width: 100%;
      justify-content: center;
    }

    .hub-label {
      margin: 0;
      font-size: 12px;
      font-weight: 600;
      color: var(--ink-muted);
      letter-spacing: 0.04em;
      text-transform: uppercase;
    }

    .manage {
      position: relative;
      padding-top: 14px;
      border-top: 1px solid var(--border);
    }

    .manage-btn {
      width: 100%;
      justify-content: space-between;
    }

    .menu {
      position: absolute;
      z-index: 20;
      left: 0;
      right: 0;
      top: calc(100% - 2px);
      display: flex;
      flex-direction: column;
      padding: 4px;
      background: var(--surface);
      border: 1px solid var(--border);
      border-radius: var(--radius);
      box-shadow: var(--shadow-lifted);
    }

    .menu-item {
      appearance: none;
      border: 0;
      background: none;
      font: inherit;
      font-size: 13px;
      text-align: left;
      color: var(--ink);
      padding: 7px 10px;
      border-radius: 6px;
      cursor: pointer;
    }

    .menu-item:hover,
    .menu-item:focus-visible {
      background: var(--surface-hover);
    }

    .menu-item:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: -2px;
    }

    .menu-item.danger {
      color: var(--danger);
    }

    .menu-sep {
      height: 1px;
      margin: 4px 2px;
      background: var(--border);
    }

    /* Dialog hosts: only their (script-clicked) triggers are hidden. */
    .hosts ::ng-deep [data-host] {
      position: absolute;
      width: 1px;
      height: 1px;
      overflow: hidden;
      clip-path: inset(50%);
      white-space: nowrap;
    }

    .jacket {
      margin: 0;
    }

    .facts {
      display: flex;
      flex-wrap: wrap;
      gap: 8px 28px;
      margin: 0;
    }

    .facts dt {
      font-size: 12px;
      color: var(--ink-muted);
    }

    .facts dd {
      margin: 0;
    }

    .chips {
      display: flex;
      flex-wrap: wrap;
      gap: 6px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    /* The files table keeps its natural width; narrow screens scroll it
       inside the card instead of the whole page. */
    .files-scroll {
      overflow-x: auto;
    }

    .path {
      font-size: 12px;
    }

    .scrim {
      display: grid;
      position: fixed;
      z-index: 10;
      background: rgb(0 0 0 / 45%);
      inset: 0;
      padding: 24px;
      place-items: center;
    }

    .dialog {
      width: 100%;
      max-width: 460px;
    }

    @media (width < 760px) {
      .detail {
        grid-template-columns: minmax(0, 1fr);
        gap: 24px;
      }

      aside {
        max-width: 200px;
      }
    }
  `,
})
export class BookDetailPage {
  /** Bound from the route parameter by withComponentInputBinding(). */
  readonly id = input.required<string>();

  private readonly books = inject(BooksService);
  private readonly downloads = inject(DownloadService);
  private readonly auth = inject(AuthService);
  private readonly router = inject(Router);
  private readonly i18n = inject(I18nService);
  private readonly covers = inject(CoverService);
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef);
  private readonly injector = inject(Injector);
  private readonly cdr = inject(ChangeDetectorRef);

  readonly error = signal<ApiError | null>(null);
  readonly confirming = signal(false);
  readonly deleteFiles = signal(false);
  readonly deleting = signal(false);
  /** Set when the server answered 409 ARCHIVE_ENTRY_NOT_DELETABLE (e.g. a stale page). */
  private readonly archiveRefused = signal(false);
  /** "Also delete files" is unavailable when any file is a ZIP entry (FR-047). */
  readonly archiveBlocked = computed(
    () => this.archiveRefused() || !!this.book()?.files.some((f) => f.archiveEntryPath !== null),
  );
  readonly downloading = signal(false);

  readonly canDownload = computed(() => this.auth.can('CAN_DOWNLOAD'));
  readonly canDelete = computed(() => this.auth.can('CAN_DELETE_BOOK'));
  readonly canEditMetadata = computed(() => this.auth.can('CAN_EDIT_METADATA'));
  readonly editing = signal(false);

  /** Manage menu (WAI-ARIA menu button pattern). */
  readonly menuOpen = signal(false);
  private readonly manageBtn = viewChild<ElementRef<HTMLButtonElement>>('manageBtn');
  private readonly menuPanel = viewChild<ElementRef<HTMLElement>>('menuPanel');

  private menuItems(): HTMLElement[] {
    const panel = this.menuPanel()?.nativeElement;
    return panel ? Array.from(panel.querySelectorAll<HTMLElement>('[role="menuitem"]')) : [];
  }

  /** Opens the menu and focuses the first item (or the last one). */
  openMenu(which: 'first' | 'last' = 'first'): void {
    this.menuOpen.set(true);
    // Render now so focus moves before the next key event can arrive.
    this.cdr.detectChanges();
    const items = this.menuItems();
    (which === 'last' ? items[items.length - 1] : items[0])?.focus();
  }

  closeMenu(restoreFocus: boolean): void {
    this.menuOpen.set(false);
    if (restoreFocus) this.manageBtn()?.nativeElement.focus();
  }

  toggleMenu(): void {
    if (this.menuOpen()) this.closeMenu(false);
    else this.openMenu();
  }

  onButtonKeydown(event: KeyboardEvent): void {
    if (event.key === 'ArrowDown' || event.key === 'Enter' || event.key === ' ') {
      event.preventDefault();
      this.openMenu();
    } else if (event.key === 'ArrowUp') {
      event.preventDefault();
      this.openMenu('last');
    } else if (event.key === 'Escape' && this.menuOpen()) {
      this.closeMenu(true);
    }
  }

  onMenuKeydown(event: KeyboardEvent): void {
    const items = this.menuItems();
    const at = items.indexOf(document.activeElement as HTMLElement);
    const go = (index: number) => {
      event.preventDefault();
      items[(index + items.length) % items.length]?.focus();
    };
    switch (event.key) {
      case 'ArrowDown':
        go(at + 1);
        break;
      case 'ArrowUp':
        go(at - 1);
        break;
      case 'Home':
        go(0);
        break;
      case 'End':
        go(items.length - 1);
        break;
      case 'Escape':
        event.preventDefault();
        this.closeMenu(true);
        break;
      case 'Tab':
        this.closeMenu(false);
        break;
    }
  }

  onDocumentClick(event: MouseEvent): void {
    if (!this.menuOpen()) return;
    const target = event.target as Node;
    if (
      this.menuPanel()?.nativeElement.contains(target) ||
      this.manageBtn()?.nativeElement.contains(target)
    ) {
      return;
    }
    this.closeMenu(false);
  }

  choose(action: 'edit' | 'cover' | 'fetch' | 'delete'): void {
    this.menuOpen.set(false);
    if (action === 'edit') {
      this.editing.set(true);
      return;
    }
    if (action === 'delete') {
      this.confirming.set(true);
      return;
    }
    // The dialogs belong to the cover/fetch components; click their own trigger.
    this.hostTrigger(action)?.click();
  }

  /** The trigger a child component renders for its dialog (`kind` = cover | fetch). */
  private hostTrigger(kind: 'cover' | 'fetch'): HTMLElement | null {
    return this.host.nativeElement.querySelector<HTMLElement>(`.hosts [data-host="${kind}"]`);
  }

  /**
   * Hides the child components' own trigger buttons: the menu items stand in
   * for them (and own the e2e test ids), so these leave the tab order and the
   * accessibility tree. Idempotent; runs after every render.
   */
  private hideHostTriggers(): void {
    this.host.nativeElement
      .querySelectorAll<HTMLElement>(
        '.hosts [data-testid="cover-open"], .hosts [data-testid="fetch-open"]',
      )
      .forEach((trigger) => {
        trigger.dataset['host'] = trigger.dataset['testid']?.startsWith('cover')
          ? 'cover'
          : 'fetch';
        trigger.removeAttribute('data-testid');
        trigger.tabIndex = -1;
        trigger.setAttribute('aria-hidden', 'true');
      });
  }

  /** Focus a dialog hands back to its (hidden) trigger goes to the Manage button. */
  onHostFocus(event: FocusEvent): void {
    if ((event.target as HTMLElement).dataset['host']) {
      this.manageBtn()?.nativeElement.focus();
    }
  }

  cancelDelete(): void {
    this.confirming.set(false);
    this.manageBtn()?.nativeElement.focus();
  }
  /** Polite announcement for assistive technology after a save. */
  readonly status = signal('');

  private readonly loaded = toSignal<Book | null>(
    toObservable(this.id).pipe(
      map((value) => Number(value)),
      switchMap((id) =>
        this.books.get(id).pipe(
          catchError((error: ApiError) => {
            this.error.set(error);
            return of(null);
          }),
        ),
      ),
    ),
    { initialValue: null },
  );

  /** The loaded book, replaced in place by a save result or a pushed update (no reload). */
  readonly book = linkedSignal<Book | null>(() => this.loaded());

  /** File chosen in the format picker; defaults to the primary file. */
  readonly pickedFile = signal<number | null>(null);

  selectedFileId(book: Book): number {
    const picked = this.pickedFile();
    if (picked !== null && book.files.some((f) => f.id === picked)) return picked;
    return (book.files.find((f) => f.primary) ?? book.files[0])?.id ?? 0;
  }

  /** Book-jacket text: "Published 1887 by Ward Lock & Co.", details, relative "Added" line. Empty fields are dropped. */
  readonly jacket = computed(() => {
    const b = this.book();
    if (!b) return null;
    const m = b.metadata;
    const locale = this.i18n.locale();
    const t = (key: string, params?: Record<string, string | number>) => this.i18n.t(key, params);

    const date = m.publishedDate ? formatPublished(m.publishedDate, locale) : null;
    const publisher = m.publisher?.trim() || null;
    const published =
      date && publisher
        ? t('books.detail.published.both', { date, publisher })
        : date
          ? t('books.detail.published.date', { date })
          : publisher
            ? t('books.detail.published.publisher', { publisher })
            : '';

    const facts: { label: string; value: string }[] = [];
    if (m.language) {
      facts.push({
        label: t('books.detail.fact.language'),
        value: languageName(m.language, locale),
      });
    }
    const isbn = m.isbn13 ?? m.isbn10;
    if (isbn) facts.push({ label: t('books.detail.fact.isbn'), value: isbn });
    if (m.pageCount)
      facts.push({ label: t('books.detail.fact.pages'), value: String(m.pageCount) });
    if (m.seriesTotal) {
      facts.push({
        label: t('books.detail.fact.seriesLength'),
        value: t('books.list.count.other', { n: m.seriesTotal }),
      });
    }

    const added = new Date(b.addedAt);
    const valid = !Number.isNaN(added.getTime());
    return {
      published,
      facts,
      added: valid ? t('books.detail.added', { when: relativeTime(added, locale) }) : '',
      addedAbsolute: valid
        ? new Intl.DateTimeFormat(locale, { dateStyle: 'long', timeStyle: 'short' }).format(added)
        : '',
    };
  });

  constructor() {
    afterEveryRender(() => this.hideHostTriggers());
    // book-update push: refetch the viewed book and merge it; an open editor keeps the user's edits.
    // (BooksService mocks in older specs have no events().)
    this.books
      .events?.()
      .pipe(takeUntilDestroyed())
      .subscribe((event) => {
        const current = this.book();
        if (event.kind !== 'update' || !current || !event.ids.includes(current.id)) return;
        this.books
          .get(current.id)
          .subscribe({ next: (fresh) => this.book.set(fresh), error: () => undefined });
      });
  }

  onSaved(updated: Book): void {
    this.book.set(updated);
    this.status.set(this.i18n.t('metadata.edit.saved'));
    this.stopEditing();
  }

  /** Candidate apply (PUT with `source`) succeeded: swap in the returned book. */
  onFetchApplied(event: { book: Book; provider: string }): void {
    this.book.set(event.book);
    const name =
      event.provider === 'openlibrary'
        ? this.i18n.t('metadata.provider.openlibrary')
        : event.provider === 'googlebooks'
          ? this.i18n.t('metadata.provider.googlebooks')
          : event.provider;
    this.status.set(this.i18n.t('metadata.fetch.applied', { provider: name }));
  }

  /** A provider cover was fetched: PROVIDER provenance, lock unchanged (A28); then re-read. */
  onProviderCover(result: CoverUpdated, provider: string): void {
    this.book.update((b) =>
      b && b.id === result.bookId
        ? {
            ...b,
            metadata: {
              ...b.metadata,
              coverUpdatedAt: result.coverUpdatedAt,
              fieldSources: { ...b.metadata.fieldSources, cover: `PROVIDER:${provider}` },
            },
          }
        : b,
    );
    this.covers.invalidate(result.bookId);
    this.books.get(result.bookId).subscribe({
      next: (fresh) => this.book.update((b) => (b && b.id === fresh.id ? fresh : b)),
      error: () => undefined,
    });
  }

  /**
   * A cover route succeeded: patch what the response tells us (new timestamp,
   * MANUAL + locked), drop the cached image so mounted covers refetch, then
   * re-read the book for the authoritative state. No page reload.
   */
  onCoverChanged(result: CoverUpdated): void {
    this.book.update((b) =>
      b && b.id === result.bookId
        ? {
            ...b,
            metadata: {
              ...b.metadata,
              coverUpdatedAt: result.coverUpdatedAt,
              coverLocked: true,
              fieldSources: { ...b.metadata.fieldSources, cover: 'MANUAL' },
            },
          }
        : b,
    );
    this.covers.invalidate(result.bookId);
    this.status.set(this.i18n.t('metadata.cover.updated'));
    this.books.get(result.bookId).subscribe({
      next: (fresh) => this.book.update((b) => (b && b.id === fresh.id ? fresh : b)),
      error: () => undefined,
    });
  }

  /** A keeper change moves to the new keeper (this book is now hidden); an unhide refetches. */
  onCopiesChanged(id: number, change: CopyChange): void {
    if (change.kind === 'keeper') {
      this.status.set(this.i18n.t('duplicates.copies.done.keeper'));
      void this.router.navigate(['/books', change.keeperId], { replaceUrl: true });
      return;
    }
    this.refresh(id);
  }

  /** Re-read the book after a keeper change or unhide (the copy count moved). */
  refresh(id: number): void {
    this.books.get(id).subscribe({
      next: (fresh) => this.book.set(fresh),
      error: (error: ApiError) => this.error.set(error),
    });
  }

  stopEditing(): void {
    this.editing.set(false);
    afterNextRender(
      () =>
        this.host.nativeElement
          .querySelector<HTMLElement>('[data-testid="manage-trigger"]')
          ?.focus(),
      { injector: this.injector },
    );
  }

  download(book: Book): void {
    this.downloading.set(true);
    const name = book.files.find((f) => f.primary)?.fileName ?? `${book.metadata.title}`;
    this.downloads.book(book.id, name).subscribe({
      next: () => this.downloading.set(false),
      error: (error: ApiError) => {
        this.downloading.set(false);
        this.error.set(error);
      },
    });
  }

  /** Hub download: the primary file uses the book-level route, another format its file route. */
  downloadSelected(book: Book): void {
    const id = this.selectedFileId(book);
    const file = book.files.find((f) => f.id === id);
    if (!file || file.primary || book.files.length < 2) {
      this.download(book);
      return;
    }
    this.downloadFile(book, file);
  }

  downloadFile(book: Book, file: BookFile): void {
    this.downloads.file(book.id, file.id, file.fileName).subscribe({
      error: (error: ApiError) => this.error.set(error),
    });
  }

  /** Base name of the ZIP that holds the entry (`fileSubPath` is the zip itself). */
  archiveName(file: BookFile): string {
    return file.fileSubPath.split(/[\\/]/).pop() ?? file.fileSubPath;
  }

  remove(book: Book): void {
    this.deleting.set(true);
    this.books.remove(book.id, this.deleteFiles() && !this.archiveBlocked()).subscribe({
      next: () => {
        this.deleting.set(false);
        this.confirming.set(false);
        void this.router.navigate(['/books']);
      },
      error: (error: ApiError) => {
        this.deleting.set(false);
        if (isArchiveEntryNotDeletable(error)) {
          // Nothing was removed: keep the dialog open and show the same explanation.
          this.archiveRefused.set(true);
          this.deleteFiles.set(false);
          return;
        }
        this.confirming.set(false);
        this.error.set(error);
      },
    });
  }
}
