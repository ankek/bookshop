import {
  ChangeDetectionStrategy,
  Component,
  ElementRef,
  computed,
  inject,
  input,
  signal,
  viewChild,
} from '@angular/core';
import { takeUntilDestroyed, toObservable } from '@angular/core/rxjs-interop';
import { FormsModule } from '@angular/forms';
import { Router, RouterLink } from '@angular/router';
import { EMPTY } from 'rxjs';
import { switchMap } from 'rxjs/operators';

import { ApiError } from '../../core/api/api';
import {
  CreateLibraryRequest,
  DEFAULT_POLL_INTERVAL_SECONDS,
  DirectoryListing,
  FileType,
  LibraryWatchHealth,
  MIN_POLL_INTERVAL_SECONDS,
  ORGANIZATION_MODES,
  OrganizationMode,
  SUPPORTED_FORMATS,
  WATCH_MODES,
  WatchMode,
} from '../../core/api/types';
import type { DuplicateHealth } from '../../core/api/duplicates.types';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { LibrariesService } from '../../core/services/libraries.service';
import { LIBRARY_ROOT, displayPath } from '../../shared/path';
import { ErrorBanner } from '../../shared/components/error-banner';
import { DuplicatesHealthComponent } from './duplicates-health.component';
import { isMassDisappearance, mechanismKey, reasonKey } from './watch-health';

/**
 * Formats a library may allow. CBX covers cbz/cbr/cb7 and AZW3 covers azw3/azw
 * server-side, so CB7 has no entry of its own. AUDIOBOOK is not a file format
 * the form offers.
 */
export const LIBRARY_FORMATS: readonly FileType[] = ['EPUB', 'PDF', 'CBX', 'FB2', 'MOBI', 'AZW3'];

@Component({
  selector: 'app-library-form-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [FormsModule, RouterLink, ErrorBanner, TranslatePipe, DuplicatesHealthComponent],
  template: `
    <section class="stack form">
      <header class="stack" style="gap: 2px">
        <a class="faint" routerLink="/libraries">{{ 'admin.libraries.form.back' | t }}</a>
        <h1>{{ isNew() ? ('admin.libraries.form.titleNew' | t) : name }}</h1>
      </header>

      <app-error-banner [error]="error()" />

      <form class="card card-pad stack" (ngSubmit)="save()">
        <label class="field">
          <span>{{ 'admin.libraries.form.name' | t }}</span>
          <input name="name" required autofocus [(ngModel)]="name" />
        </label>

        <div class="field">
          <span class="label">{{ 'admin.libraries.form.folders' | t }}</span>
          @for (path of paths(); track $index) {
            <div class="row path-row">
              <input
                class="mono"
                [value]="path"
                (input)="setPath($index, $any($event.target).value)"
              />
              <button type="button" class="btn btn-ghost btn-sm" (click)="removePath($index)">
                {{ 'admin.libraries.form.remove' | t }}
              </button>
            </div>
          }
          <div class="row">
            <button type="button" class="btn btn-secondary btn-sm" (click)="openPicker()">
              {{ 'admin.libraries.form.browse' | t }}
            </button>
            <button type="button" class="btn btn-ghost btn-sm" (click)="addPath(LIBRARY_ROOT)">
              {{ 'admin.libraries.form.addRoot' | t }}
            </button>
          </div>
          <span class="hint">
            {{ 'admin.libraries.form.pathsHint' | t: { root: '.', example: 'fiction' } }}
          </span>
        </div>

        <label class="field">
          <span>{{ 'admin.libraries.form.organization' | t }}</span>
          <select name="mode" [(ngModel)]="organizationMode">
            @for (mode of modes; track mode) {
              <option [value]="mode">{{ label(mode) }}</option>
            }
          </select>
          <span class="hint">
            {{ 'admin.libraries.form.organizationHint' | t }}
          </span>
        </label>

        <div class="field">
          <span class="label">{{ 'admin.libraries.form.formats' | t }}</span>
          <div class="row" style="flex-wrap: wrap; gap: 14px">
            @for (format of formats; track format) {
              <label class="checkbox">
                <input
                  type="checkbox"
                  [checked]="allowed().includes(format)"
                  (change)="toggleFormat(format, $any($event.target).checked)"
                />
                <span>{{ 'formats.label.' + format | t }}</span>
              </label>
            }
          </div>
          <span class="hint">
            {{ 'admin.libraries.form.priorityHint' | t }}
            <strong>{{
              priority().join(' → ') || ('admin.libraries.form.noneSelected' | t)
            }}</strong>
          </span>
        </div>

        <div class="field archives">
          <label class="checkbox">
            <input
              #archivesBox
              type="checkbox"
              name="scanArchives"
              [checked]="scanArchives()"
              (change)="onArchivesToggle($any($event.target).checked)"
              aria-describedby="archives-help"
            />
            <span>{{ 'archives.form.toggle' | t }}</span>
          </label>
          <div class="hint stack" id="archives-help" style="gap: 2px">
            <span>{{ 'archives.form.help.kept' | t }}</span>
            <span>{{ 'archives.form.help.never' | t }}</span>
            <span>{{ 'archives.form.help.bookPerFolder' | t }}</span>
          </div>
        </div>

        <fieldset class="field watch">
          <legend class="label">{{ 'watch.title' | t }}</legend>
          <label class="checkbox">
            <input
              type="checkbox"
              name="watch"
              [checked]="watch()"
              (change)="watch.set($any($event.target).checked)"
            />
            <span>{{ 'watch.toggle' | t }}</span>
          </label>
          <span class="hint">{{ 'watch.toggle.hint' | t }}</span>

          <label class="field">
            <span>{{ 'watch.mode.label' | t }}</span>
            <select
              name="watchMode"
              [disabled]="!watch()"
              [ngModel]="watchMode()"
              (ngModelChange)="watchMode.set($event)"
              aria-describedby="watch-mode-hint"
            >
              @for (mode of watchModes; track mode) {
                <option [value]="mode">
                  {{ (mode === 'AUTO' ? 'watch.mode.auto' : 'watch.mode.poll') | t }}
                </option>
              }
            </select>
            <span class="hint" id="watch-mode-hint">{{ 'watch.mode.hint' | t }}</span>
          </label>

          <label class="field">
            <span>{{ 'watch.poll.label' | t }}</span>
            <input
              type="number"
              name="pollIntervalSeconds"
              inputmode="numeric"
              step="1"
              [min]="minPoll"
              [disabled]="!watch()"
              [ngModel]="pollInterval()"
              (ngModelChange)="pollInterval.set($event)"
              [attr.aria-invalid]="pollValid() ? null : 'true'"
              aria-describedby="watch-poll-hint"
            />
            <span class="hint" id="watch-poll-hint">{{ 'watch.poll.hint' | t }}</span>
            @if (watch() && !pollValid()) {
              <span class="field-error" role="alert">{{ 'watch.poll.invalid' | t }}</span>
            }
          </label>

          <p class="hint" id="watch-returning-help">{{ 'watch.help.returning' | t }}</p>
        </fieldset>

        @if (!isNew()) {
          <app-duplicates-health
            [duplicates]="duplicates()"
            [libraryId]="+id()!"
            [libraryName]="name"
          />
          <section class="card card-pad stack health" aria-labelledby="watch-health-title">
            <h2 id="watch-health-title">{{ 'watch.health.title' | t }}</h2>
            @if (health(); as w) {
              <dl class="facts-list">
                <div>
                  <dt>{{ 'watch.health.enabled' | t }}</dt>
                  <dd>
                    <span class="status" [class]="w.enabled ? 'status-ok' : 'status-idle'">
                      {{ (w.enabled ? 'watch.health.enabled' : 'watch.health.disabled') | t }}
                    </span>
                  </dd>
                </div>
                <div>
                  <dt>{{ 'watch.health.mechanism' | t }}</dt>
                  <dd>{{ mechanismKey(w) | t }}</dd>
                </div>
                <div>
                  <dt>{{ 'watch.health.mode' | t }}</dt>
                  <dd>{{ (w.mode === 'AUTO' ? 'watch.mode.auto' : 'watch.mode.poll') | t }}</dd>
                </div>
                <div>
                  <dt>{{ 'watch.health.fallback' | t }}</dt>
                  <dd>
                    @if (w.fallbackReason) {
                      {{ w.fallbackReason }}
                    } @else {
                      {{ 'watch.health.none' | t }}
                    }
                  </dd>
                </div>
              </dl>
              @if (reason(w); as key) {
                <div class="banner banner-warning stack" role="status">
                  @if (massDisappearance(w)) {
                    <strong>{{ 'watch.massDisappearance.title' | t }}</strong>
                  }
                  <span>
                    {{ key | t: { reason: w.fallbackReason ?? '' } }}
                  </span>
                  @if (massDisappearance(w)) {
                    <span>{{ 'watch.massDisappearance.action' | t }}</span>
                  }
                </div>
              }
            } @else if (healthFailed()) {
              <p class="muted">{{ 'watch.health.unavailable' | t }}</p>
            } @else {
              <p class="muted">{{ 'watch.health.loading' | t }}</p>
            }
          </section>
        }

        <div class="row" style="justify-content: space-between">
          <div class="row">
            <button class="btn btn-primary" type="submit" [disabled]="busy() || !valid()">
              {{
                busy()
                  ? ('admin.libraries.form.saving' | t)
                  : isNew()
                    ? ('admin.libraries.form.create' | t)
                    : ('admin.libraries.form.save' | t)
              }}
            </button>
            <a class="btn btn-ghost" routerLink="/libraries">{{
              'admin.libraries.form.cancel' | t
            }}</a>
          </div>

          @if (!isNew()) {
            <button type="button" class="btn btn-ghost" (click)="confirmDelete.set(true)">
              {{ 'admin.libraries.form.delete' | t }}
            </button>
          }
        </div>
      </form>

      @if (savedNeedsScan()) {
        <div class="banner banner-warning stack" role="status">
          <span>{{ 'archives.form.saved' | t }}</span>
          @if (scanStarted()) {
            <span>{{ 'archives.form.scanStarted' | t }}</span>
          }
          <div class="row">
            <button
              type="button"
              class="btn btn-primary btn-sm"
              [disabled]="scanStarted()"
              (click)="scanNow()"
            >
              {{ 'archives.form.scanNow' | t }}
            </button>
            <button type="button" class="btn btn-ghost btn-sm" (click)="finish()">
              {{ 'archives.form.done' | t }}
            </button>
          </div>
        </div>
      }

      @if (confirmDisable()) {
        <div
          class="scrim"
          role="dialog"
          aria-modal="true"
          aria-labelledby="archives-confirm-title"
          aria-describedby="archives-confirm-body"
          (keydown)="onConfirmKey($event)"
        >
          <div class="card card-pad stack dialog">
            <h2 id="archives-confirm-title">{{ 'archives.form.confirm.title' | t }}</h2>
            <p id="archives-confirm-body">
              @if (archivesCount(); as n) {
                {{ 'archives.form.confirm.bodyCount' | t: { count: n } }}
              } @else {
                {{ 'archives.form.confirm.bodyGeneric' | t }}
              }
            </p>
            <div class="row" style="justify-content: flex-end">
              <button
                #confirmCancel
                type="button"
                class="btn btn-secondary btn-sm"
                (click)="cancelDisable()"
              >
                {{ 'archives.form.confirm.cancel' | t }}
              </button>
              <button
                #confirmAccept
                type="button"
                class="btn btn-danger btn-sm"
                (click)="acceptDisable()"
              >
                {{ 'archives.form.confirm.accept' | t }}
              </button>
            </div>
          </div>
        </div>
      }

      @if (confirmDelete()) {
        <div class="banner banner-error stack">
          <strong>{{ 'admin.libraries.form.delete.title' | t }}</strong>
          <span>
            {{ 'admin.libraries.form.delete.body' | t }}
          </span>
          <div class="row">
            <button class="btn btn-danger btn-sm" (click)="remove()">
              {{ 'admin.libraries.form.delete.confirm' | t }}
            </button>
            <button class="btn btn-ghost btn-sm" (click)="confirmDelete.set(false)">
              {{ 'admin.libraries.form.delete.cancel' | t }}
            </button>
          </div>
        </div>
      }

      @if (picker(); as listing) {
        <div
          class="scrim"
          role="dialog"
          aria-modal="true"
          [attr.aria-label]="'admin.libraries.form.picker.title' | t"
        >
          <div class="card card-pad stack dialog">
            <div class="spread">
              <h2 class="mono truncate">{{ show(listing.path) }}</h2>
              <button class="btn btn-ghost btn-sm" (click)="picker.set(null)">
                {{ 'admin.libraries.form.picker.close' | t }}
              </button>
            </div>

            <div class="listing">
              @if (listing.parent !== null) {
                <button type="button" class="entry" (click)="browse(listing.parent!)">
                  ../ <span class="faint">{{ 'admin.libraries.form.picker.up' | t }}</span>
                </button>
              }
              @for (dir of listing.directories; track dir.path) {
                <button type="button" class="entry" (click)="browse(dir.path)">
                  {{ dir.name }}
                </button>
              } @empty {
                <p class="muted" style="padding: 8px">
                  {{ 'admin.libraries.form.picker.empty' | t }}
                </p>
              }
            </div>

            <div class="row" style="justify-content: flex-end">
              <button class="btn btn-primary btn-sm" (click)="choose(listing.path)">
                {{ 'admin.libraries.form.picker.use' | t }}
              </button>
            </div>
          </div>
        </div>
      }
    </section>
  `,
  styles: `
    .form {
      max-width: 680px;
    }

    .path-row input {
      flex: 1;
    }

    .watch,
    .archives {
      margin: 0;
      padding: 0;
      border: none;
    }

    .field-error {
      color: var(--danger);
      font-size: 13px;
      font-weight: 600;
    }

    .field-error::before {
      content: '! ';
    }

    .facts-list {
      display: grid;
      gap: 8px;
      margin: 0;
    }

    .facts-list > div {
      display: flex;
      gap: 12px;
    }

    .facts-list dt {
      min-width: 140px;
      color: var(--ink-muted);
    }

    .facts-list dd {
      margin: 0;
    }

    code {
      padding: 1px 4px;
      border-radius: 4px;
      background: var(--surface-sunken);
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
      max-width: 520px;
    }

    .listing {
      display: flex;
      overflow-y: auto;
      flex-direction: column;
      max-height: 320px;
      border: 1px solid var(--border);
      border-radius: var(--radius);
    }

    .entry {
      padding: 8px 12px;
      border: none;
      border-bottom: 1px solid var(--border);
      background: none;
      color: inherit;
      font: inherit;
      text-align: left;
      cursor: pointer;
    }

    .entry:hover {
      background: var(--surface-hover);
    }

    .entry:last-child {
      border-bottom: none;
    }
  `,
})
export class LibraryFormPage {
  /** Absent on /libraries/new. */
  readonly id = input<string | undefined>(undefined);

  private readonly libraries = inject(LibrariesService);
  private readonly router = inject(Router);

  readonly modes = ORGANIZATION_MODES;
  readonly formats = LIBRARY_FORMATS;
  readonly LIBRARY_ROOT = LIBRARY_ROOT;
  readonly watchModes = WATCH_MODES;
  readonly minPoll = MIN_POLL_INTERVAL_SECONDS;
  readonly mechanismKey = mechanismKey;

  name = '';
  organizationMode: OrganizationMode = 'AUTO_DETECT';

  /** Pre-checked on create (FR-045); loaded from the library on edit. */
  readonly scanArchives = signal(true);
  private readonly savedScanArchives = signal<boolean | null>(null);
  /** Null until health loads; a failed health request leaves the generic wording (A31). */
  readonly archivesCount = signal<number | null>(null);
  readonly confirmDisable = signal(false);
  readonly savedNeedsScan = signal(false);
  readonly scanStarted = signal(false);
  private readonly archivesBox = viewChild<ElementRef<HTMLInputElement>>('archivesBox');
  private readonly confirmCancel = viewChild<ElementRef<HTMLButtonElement>>('confirmCancel');
  private readonly confirmAccept = viewChild<ElementRef<HTMLButtonElement>>('confirmAccept');

  readonly watch = signal(false);
  readonly watchMode = signal<WatchMode>('AUTO');
  readonly pollInterval = signal<number | null>(DEFAULT_POLL_INTERVAL_SECONDS);
  readonly health = signal<LibraryWatchHealth | null>(null);
  readonly healthFailed = signal(false);
  readonly duplicates = signal<DuplicateHealth | null>(null);

  readonly paths = signal<string[]>([LIBRARY_ROOT]);
  readonly allowed = signal<FileType[]>([...SUPPORTED_FORMATS]);
  /** Order is kept exactly as saved; newly enabled formats append, disabled ones drop. */
  readonly priority = signal<FileType[]>([...SUPPORTED_FORMATS]);
  readonly error = signal<ApiError | null>(null);
  readonly busy = signal(false);
  readonly confirmDelete = signal(false);
  readonly picker = signal<DirectoryListing | null>(null);

  readonly isNew = computed(() => !this.id());

  constructor() {
    // Reading the input here directly would see its default rather than the
    // route's value — inputs are bound after construction — so the load tracks
    // the signal, which also reloads if the route id changes under the same
    // component instance.
    toObservable(this.id)
      .pipe(
        switchMap((id) => (id ? this.libraries.get(Number(id)) : EMPTY)),
        takeUntilDestroyed(),
      )
      .subscribe({
        next: (library) => {
          this.name = library.name;
          this.organizationMode = library.organizationMode;
          this.paths.set(library.paths.map((p) => p.path));
          this.allowed.set(library.allowedFormats);
          this.priority.set(library.formatPriority);
          this.scanArchives.set(library.scanArchives);
          this.savedScanArchives.set(library.scanArchives);
          this.watch.set(library.watch);
          this.watchMode.set(library.watchMode);
          this.pollInterval.set(library.pollIntervalSeconds);
        },
        error: (error: ApiError) => this.error.set(error),
      });

    // Health: fetched once per library, then kept current by the push topic.
    toObservable(this.id)
      .pipe(
        switchMap((id) => {
          this.health.set(null);
          this.duplicates.set(null);
          this.archivesCount.set(null);
          this.healthFailed.set(false);
          return id ? this.libraries.health(Number(id)) : EMPTY;
        }),
        takeUntilDestroyed(),
      )
      .subscribe({
        next: (h) => {
          this.health.set(h.watch ?? null);
          this.archivesCount.set(h.archives?.count ?? null);
          this.duplicates.set(h.duplicates ?? null);
        },
        error: () => this.healthFailed.set(true),
      });

    this.libraries
      .healthEvents()
      .pipe(takeUntilDestroyed())
      .subscribe((h) => {
        if (String(h.libraryId) !== this.id()) return;
        if (h.watch) this.health.set(h.watch);
        if (h.archives) this.archivesCount.set(h.archives.count);
        if (h.duplicates) this.duplicates.set(h.duplicates);
      });
  }

  reason(w: LibraryWatchHealth): string | null {
    return reasonKey(w);
  }

  massDisappearance(w: LibraryWatchHealth): boolean {
    return isMassDisappearance(w);
  }

  /** Whole seconds, at least the server minimum (A23). Only enforced while watching. */
  pollValid(): boolean {
    const v = this.pollInterval();
    return !this.watch() || (Number.isInteger(v) && (v as number) >= MIN_POLL_INTERVAL_SECONDS);
  }

  show(path: string): string {
    return displayPath(path);
  }

  label(mode: OrganizationMode): string {
    return mode
      .toLowerCase()
      .replace(/_/g, ' ')
      .replace(/^./, (c) => c.toUpperCase());
  }

  valid(): boolean {
    return (
      this.name.trim().length > 0 &&
      this.paths().some((p) => p.trim().length > 0) &&
      this.allowed().length > 0 &&
      this.pollValid()
    );
  }

  setPath(index: number, value: string): void {
    this.paths.update((paths) => paths.map((path, i) => (i === index ? value : path)));
  }

  addPath(value: string): void {
    this.paths.update((paths) => (paths.includes(value) ? paths : [...paths, value]));
  }

  removePath(index: number): void {
    this.paths.update((paths) => paths.filter((_, i) => i !== index));
  }

  toggleFormat(format: FileType, on: boolean): void {
    this.allowed.update((formats) =>
      on ? [...new Set([...formats, format])] : formats.filter((f) => f !== format),
    );
    this.priority.update((formats) =>
      on ? [...new Set([...formats, format])] : formats.filter((f) => f !== format),
    );
  }

  openPicker(): void {
    this.browse(LIBRARY_ROOT);
  }

  browse(path: string): void {
    this.libraries.browse(path).subscribe({
      next: (listing) => this.picker.set(listing),
      error: (error: ApiError) => {
        this.picker.set(null);
        this.error.set(error);
      },
    });
  }

  choose(path: string): void {
    this.picker.set(null);
    this.paths.update((paths) => {
      // Choosing a real folder replaces a bare root row rather than adding to
      // it: scanning both would walk the same files twice.
      const kept = paths.filter((p) => p.trim() && p !== LIBRARY_ROOT);
      return kept.includes(path) ? kept : [...kept, path];
    });
  }

  save(): void {
    if (this.busy() || !this.valid()) return;
    this.busy.set(true);
    this.error.set(null);

    const body: CreateLibraryRequest = {
      name: this.name.trim(),
      paths: this.paths()
        .map((p) => p.trim())
        .filter(Boolean),
      organizationMode: this.organizationMode,
      allowedFormats: this.allowed(),
      formatPriority: this.priority(),
      scanArchives: this.scanArchives(),
      watch: this.watch(),
      watchMode: this.watchMode(),
      ...(this.pollValid() && this.pollInterval() !== null
        ? { pollIntervalSeconds: this.pollInterval() as number }
        : {}),
      fileNamingPattern: null,
    };

    const id = this.id();
    const request = id ? this.libraries.update(Number(id), body) : this.libraries.create(body);

    request.subscribe({
      next: () => {
        this.busy.set(false);
        // The flag only takes effect at the next scan, so offer one (A6).
        if (id && body.scanArchives !== this.savedScanArchives()) {
          this.savedScanArchives.set(body.scanArchives ?? null);
          this.savedNeedsScan.set(true);
          return;
        }
        void this.router.navigate(['/libraries']);
      },
      error: (error: ApiError) => {
        this.busy.set(false);
        this.error.set(error);
      },
    });
  }

  /** Checking is immediate; un-checking an existing library asks first. */
  onArchivesToggle(on: boolean): void {
    if (on || this.isNew()) {
      this.scanArchives.set(on);
      return;
    }
    this.confirmDisable.set(true);
    setTimeout(() => this.confirmCancel()?.nativeElement.focus());
  }

  acceptDisable(): void {
    this.scanArchives.set(false);
    this.closeConfirm();
  }

  cancelDisable(): void {
    this.scanArchives.set(true);
    const box = this.archivesBox()?.nativeElement;
    if (box) box.checked = true;
    this.closeConfirm();
  }

  /** Esc cancels; Tab is kept inside the two dialog buttons. */
  onConfirmKey(event: KeyboardEvent): void {
    if (event.key === 'Escape') {
      event.preventDefault();
      this.cancelDisable();
    } else if (event.key === 'Tab') {
      const first = this.confirmCancel()?.nativeElement;
      const last = this.confirmAccept()?.nativeElement;
      if (!first || !last) return;
      if (event.shiftKey && document.activeElement === first) {
        event.preventDefault();
        last.focus();
      } else if (!event.shiftKey && document.activeElement === last) {
        event.preventDefault();
        first.focus();
      }
    }
  }

  private closeConfirm(): void {
    this.confirmDisable.set(false);
    this.archivesBox()?.nativeElement.focus();
  }

  scanNow(): void {
    const id = this.id();
    if (!id) return;
    this.libraries.scan(Number(id)).subscribe({
      next: () => this.scanStarted.set(true),
      error: (error: ApiError) => this.error.set(error),
    });
  }

  finish(): void {
    void this.router.navigate(['/libraries']);
  }

  remove(): void {
    const id = this.id();
    if (!id) return;
    this.libraries.remove(Number(id)).subscribe({
      next: () => void this.router.navigate(['/libraries']),
      error: (error: ApiError) => {
        this.confirmDelete.set(false);
        this.error.set(error);
      },
    });
  }
}
