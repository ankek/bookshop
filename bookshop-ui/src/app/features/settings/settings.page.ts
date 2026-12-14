import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { FormsModule } from '@angular/forms';

import { ApiError } from '../../core/api/api';
import { AppSettings, UpdateSettingsRequest } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { SettingsService } from '../../core/services/settings.service';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { ErrorBanner } from '../../shared/components/error-banner';
import { SettingsMetadataComponent } from '../metadata/settings-metadata.component';

/** Mirrors the server's bounds (§7.6) so the obvious mistakes never round-trip. */
const MAX_APP_NAME = 64;
const MIN_PAGE_SIZE = 1;
const MAX_PAGE_SIZE = 200;

/**
 * Server settings — administrator only.
 *
 * The screen's whole job is to make one distinction unmistakable: the top card
 * holds values stored in the database that this form changes, and the bottom
 * card holds values that came from environment variables and cannot be changed
 * from here. Presenting them as one undifferentiated list of rows would invite
 * an administrator to try to switch off safe mode in the UI, fail, and mistrust
 * the screen. So the read-only half is visually a report, not a form: no
 * inputs, monospace values, and a sentence saying where they actually come from.
 *
 * Client-side validation duplicates the server's bounds deliberately. The
 * server remains the check that matters — this only spares a round trip, and
 * when the server does reject, its per-field `details` are rendered verbatim
 * rather than replaced with a message of our own.
 */
@Component({
  selector: 'app-settings-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [FormsModule, ErrorBanner, TranslatePipe, SettingsMetadataComponent],
  template: `
    <section class="stack page">
      <header class="stack" style="gap: 2px">
        <h1>{{ 'admin.settings.title' | t }}</h1>
        <span class="muted">{{ 'admin.settings.subtitle' | t }}</span>
      </header>

      <app-error-banner [error]="error()" />

      @if (settings(); as current) {
        <div class="layout">
          <nav class="toc" [attr.aria-label]="'admin.settings.nav' | t" data-testid="settings-toc">
            <ul>
              <li>
                <a href="#settings-application" (click)="jump($event, 'settings-application')">{{
                  'admin.settings.application' | t
                }}</a>
              </li>
              @if (current.metadata) {
                <li>
                  <a href="#settings-metadata" (click)="jump($event, 'settings-metadata')">{{
                    'metadata.settings.title' | t
                  }}</a>
                </li>
              }
              <li>
                <a href="#settings-runtime" (click)="jump($event, 'settings-runtime')">{{
                  'admin.settings.runtime' | t
                }}</a>
              </li>
            </ul>
          </nav>
          <div class="stack sections">
            <form class="card card-pad stack" id="settings-application" (ngSubmit)="save()">
              <h2>{{ 'admin.settings.application' | t }}</h2>

              <label class="field">
                <span class="label">{{ 'admin.settings.name' | t }}</span>
                <input
                  name="appName"
                  autocomplete="off"
                  [class.invalid]="nameError() !== null"
                  [(ngModel)]="appName"
                />
                <span class="hint">
                  {{ 'admin.settings.name.hint' | t }}
                </span>
                @if (nameError(); as message) {
                  <span class="hint error-text">{{ message }}</span>
                }
              </label>

              <label class="field">
                <span class="label">{{ 'admin.settings.pageSize' | t }}</span>
                <input
                  name="defaultPageSize"
                  type="number"
                  inputmode="numeric"
                  [min]="minPageSize"
                  [max]="maxPageSize"
                  [class.invalid]="pageSizeError() !== null"
                  [(ngModel)]="defaultPageSize"
                />
                <span class="hint">
                  {{ 'admin.settings.pageSize.hint' | t: { min: minPageSize, max: maxPageSize } }}
                </span>
                @if (pageSizeError(); as message) {
                  <span class="hint error-text">{{ message }}</span>
                }
              </label>

              <div class="row">
                <button
                  class="btn btn-primary"
                  type="submit"
                  [disabled]="busy() || !dirty() || !valid()"
                >
                  {{ (busy() ? 'admin.settings.saving' : 'admin.settings.save') | t }}
                </button>
                @if (dirty()) {
                  <button class="btn btn-ghost" type="button" (click)="revert(current)">
                    {{ 'admin.settings.revert' | t }}
                  </button>
                }
                @if (saved() && !dirty()) {
                  <span class="status status-ok">{{ 'admin.settings.saved' | t }}</span>
                }
              </div>
            </form>

            @if (current.metadata; as metadata) {
              <app-settings-metadata
                [settings]="metadata"
                (settingsSaved)="onMetadataSaved($event)"
              />
            }

            <div class="card card-pad stack" id="settings-runtime">
              <div class="stack" style="gap: 4px">
                <h2>{{ 'admin.settings.runtime' | t }}</h2>
                <p class="muted" style="margin: 0">
                  {{ 'admin.settings.runtime.hint' | t }}
                </p>
              </div>

              <div class="card">
                <table class="table">
                  <caption class="sr-only">
                    {{
                      'admin.settings.runtime.caption' | t
                    }}
                  </caption>
                  <tbody>
                    <tr>
                      <th scope="row">{{ 'admin.settings.version' | t }}</th>
                      <td class="mono">{{ current.runtime.version }}</td>
                    </tr>
                    <tr>
                      <th scope="row">{{ 'admin.settings.safeMode' | t }}</th>
                      <td>
                        @if (current.runtime.readOnlyStorage) {
                          <span class="status status-running">{{
                            'admin.settings.safeMode.active' | t
                          }}</span>
                          <span class="hint">
                            {{ 'admin.settings.safeMode.active.hint' | t }}
                          </span>
                        } @else {
                          <span class="status status-idle">{{
                            'admin.settings.safeMode.off' | t
                          }}</span>
                          <span class="hint">{{ 'admin.settings.safeMode.off.hint' | t }}</span>
                        }
                      </td>
                    </tr>
                    <tr>
                      <th scope="row">{{ 'admin.settings.libraryRoot' | t }}</th>
                      <td class="mono">{{ current.runtime.libraryRoot }}</td>
                    </tr>
                    <tr>
                      <th scope="row">{{ 'admin.settings.importRoot' | t }}</th>
                      <td class="mono">{{ current.runtime.importRoot }}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
            </div>
          </div>
        </div>
      } @else if (!error()) {
        <p class="muted">{{ 'admin.common.loading' | t }}</p>
      }
    </section>
  `,
  styles: `
    .table .mono,
    .table .hint {
      overflow-wrap: anywhere;
    }

    .page {
      max-width: 1080px;
    }

    .layout {
      display: grid;
      gap: 16px;
      align-items: start;
    }

    .sections {
      min-width: 0;
      max-width: 860px;
    }

    .toc ul {
      display: flex;
      flex-wrap: wrap;
      gap: 6px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    .toc a {
      display: block;
      padding: 6px 12px;
      border: 1px solid var(--border-strong);
      border-radius: 999px;
      background: var(--surface);
      color: var(--ink-muted);
      font-size: 13px;
      font-weight: 550;
    }

    .toc a:hover {
      background: var(--surface-hover);
      color: var(--ink);
    }

    .toc a:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }

    @media (min-width: 900px) {
      .layout {
        grid-template-columns: 160px minmax(0, 1fr);
      }

      .toc {
        position: sticky;
        top: 16px;
      }

      .toc ul {
        flex-direction: column;
        gap: 2px;
      }

      .toc a {
        border-color: transparent;
        border-radius: var(--radius);
        background: transparent;
      }
    }

    #settings-application,
    #settings-metadata,
    #settings-runtime {
      scroll-margin-top: 16px;
    }

    th[scope='row'] {
      width: 150px;
      text-transform: none;
      letter-spacing: 0;
      font-size: 13px;
      color: var(--ink-muted);
    }

    td .hint {
      display: block;
      margin-top: 4px;
    }

    input.invalid {
      border-color: var(--danger);
    }

    .error-text {
      color: var(--danger);
    }
  `,
})
export class SettingsPage {
  private readonly settingsApi = inject(SettingsService);
  private readonly auth = inject(AuthService);
  private readonly i18n = inject(I18nService);

  readonly minPageSize = MIN_PAGE_SIZE;
  readonly maxPageSize = MAX_PAGE_SIZE;

  appName = '';
  defaultPageSize: number | null = null;

  readonly settings = signal<AppSettings | null>(null);
  readonly error = signal<ApiError | null>(null);
  readonly busy = signal(false);
  readonly saved = signal(false);

  constructor() {
    this.load();
  }

  // These are methods, not computed signals: they read `appName` and
  // `defaultPageSize`, which ngModel writes as plain properties. A computed()
  // would memoize against signal dependencies it does not have and go stale on
  // every keystroke. A method re-runs with change detection, which is exactly
  // when the answer can have changed.
  nameError(): string | null {
    const name = this.appName.trim();
    if (name.length === 0) return this.i18n.t('admin.settings.name.empty');
    if (name.length > MAX_APP_NAME)
      return this.i18n.t('admin.settings.name.tooLong', { max: MAX_APP_NAME });
    return null;
  }

  pageSizeError(): string | null {
    const size = this.defaultPageSize;
    if (size === null || Number.isNaN(size) || !Number.isInteger(size)) {
      return this.i18n.t('admin.settings.pageSize.integer');
    }
    if (size < MIN_PAGE_SIZE || size > MAX_PAGE_SIZE) {
      return this.i18n.t('admin.settings.pageSize.range', {
        min: MIN_PAGE_SIZE,
        max: MAX_PAGE_SIZE,
      });
    }
    return null;
  }

  valid(): boolean {
    return this.nameError() === null && this.pageSizeError() === null;
  }

  dirty(): boolean {
    const current = this.settings();
    if (!current) return false;
    return (
      this.appName.trim() !== current.appName || this.defaultPageSize !== current.defaultPageSize
    );
  }

  /** In-page anchor: scroll and move focus to the card without touching the router URL. */
  jump(event: Event, id: string): void {
    event.preventDefault();
    const target = document.getElementById(id);
    if (!target) return;
    target.scrollIntoView?.({ block: 'start' });
    const heading = target.querySelector<HTMLElement>('h2');
    if (heading) {
      heading.tabIndex = -1;
      heading.focus({ preventScroll: true });
    }
  }

  revert(current: AppSettings): void {
    this.fill(current);
    this.saved.set(false);
  }

  /**
   * The metadata section saves on its own. Only its block is merged in, so the application
   * form above keeps whatever the administrator has typed but not yet saved.
   */
  onMetadataSaved(updated: AppSettings): void {
    this.settings.update((current) =>
      current ? { ...current, metadata: updated.metadata ?? current.metadata } : current,
    );
  }

  save(): void {
    const current = this.settings();
    if (!current || this.busy() || !this.valid() || !this.dirty()) return;

    this.busy.set(true);
    this.error.set(null);
    this.saved.set(false);

    // Only what actually changed. The server merges onto a fresh read, so a
    // field left out is one this administrator is not competing over.
    const body: UpdateSettingsRequest = {};
    if (this.appName.trim() !== current.appName) body.appName = this.appName.trim();
    if (this.defaultPageSize !== current.defaultPageSize) {
      body.defaultPageSize = this.defaultPageSize as number;
    }

    this.settingsApi.update(body).subscribe({
      next: (updated) => {
        this.busy.set(false);
        this.saved.set(true);
        this.settings.set(updated);
        this.fill(updated);
        // The rail and the browser tab render the app name from the public
        // subset, so a rename that did not refresh it would look like it had
        // not taken effect until the next sign-in.
        this.auth.loadPublicSettings().subscribe({ error: () => undefined });
      },
      error: (error: ApiError) => {
        this.busy.set(false);
        this.error.set(error);
      },
    });
  }

  private load(): void {
    this.settingsApi.get().subscribe({
      next: (loaded) => {
        this.settings.set(loaded);
        this.fill(loaded);
      },
      error: (error: ApiError) => this.error.set(error),
    });
  }

  private fill(from: AppSettings): void {
    this.appName = from.appName;
    this.defaultPageSize = from.defaultPageSize;
  }
}
