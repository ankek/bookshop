import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { RouterLink } from '@angular/router';

import { ApiError } from '../../core/api/api';
import { AuditLogEntry, AuditQuery, Page } from '../../core/api/types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { AuditService } from '../../core/services/audit.service';
import { ErrorBanner } from '../../shared/components/error-banner';
import { Paginator } from '../../shared/components/paginator';

/** Mirrors bookshop-api/internal/audit/actions.go Actions(). */
export const AUDIT_ACTIONS = [
  'LIBRARY_SCAN_START',
  'USER_CREATE',
  'USER_PERMISSIONS_CHANGE',
  'USER_DELETE',
  'USER_PASSWORD_CHANGE',
  'BOOK_DELETE',
  'BOOK_FILE_DELETE',
  'LOGIN_SUCCESS',
  'LOGIN_FAILURE',
  'LOGOUT',
  'LOGIN_RATE_LIMITED',
  'REFRESH_RATE_LIMITED',
  'SETUP_COMPLETED',
  'LIBRARY_CREATE',
  'LIBRARY_UPDATE',
  'LIBRARY_DELETE',
  'SETTINGS_UPDATE',
  'TASK_CANCEL',
  'AUDIT_VERIFY_START',
  'BOOKS_PURGE',
  'AUDIT_PURGE',
  'SESSION_REVOKE',
] as const;

const PAGE_SIZE = 20;

/**
 * Converts a `<input type="date">` value (YYYY-MM-DD) to RFC 3339 UTC.
 *
 * The day is read in the browser's local zone. `to` is exclusive on the server,
 * so a "to" date maps to the START of the FOLLOWING day: choosing 2026-09-14
 * includes every entry on the 14th, which is what a user picking an end date
 * expects. `from` maps to the start of the chosen day (inclusive).
 */
export function dateToRfc3339(value: string, endOfDay: boolean): string | undefined {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(value);
  if (!m) return undefined;
  const d = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]) + (endOfDay ? 1 : 0));
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}

/** Compact `key: value` rendering; values are plain text, never HTML. */
export function formatDetails(details: Record<string, unknown> | null | undefined): string {
  if (!details) return '';
  return Object.entries(details)
    .map(([k, v]) => `${k}: ${typeof v === 'object' && v !== null ? JSON.stringify(v) : String(v)}`)
    .join(', ');
}

@Component({
  selector: 'app-audit-list-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, TranslatePipe, ErrorBanner, Paginator],
  template: `
    <section class="stack">
      <header class="spread">
        <h1>{{ 'audit.title' | t }}</h1>
        <button type="button" class="btn btn-primary" [disabled]="verifying()" (click)="verify()">
          {{ 'audit.verify' | t }}
        </button>
      </header>

      <div role="status">
        @if (verifyNotice(); as notice) {
          <p class="banner">
            {{ notice === 'started' ? ('audit.verify.started' | t) : ('audit.verify.running' | t) }}
            <a routerLink="/tasks">{{ 'audit.verify.viewTask' | t }}</a>
          </p>
        }
      </div>
      <app-error-banner [error]="verifyError()" />

      <form class="card stack" [attr.aria-label]="'audit.filters' | t" (submit)="apply($event)">
        <fieldset class="actions">
          <legend>{{ 'audit.filter.action' | t }}</legend>
          @for (a of actionOptions; track a.value) {
            <label class="check">
              <input
                type="checkbox"
                [value]="a.value"
                [checked]="draftActions().includes(a.value)"
                (change)="toggleAction(a.value, $any($event.target).checked)"
              />
              {{ a.label }}
            </label>
          }
        </fieldset>
        <div class="row">
          <label for="audit-actor">{{ 'audit.filter.actor' | t }}</label>
          <input
            id="audit-actor"
            type="text"
            [value]="draftActor()"
            (input)="draftActor.set($any($event.target).value)"
          />
          <label for="audit-from">{{ 'audit.filter.from' | t }}</label>
          <input
            id="audit-from"
            type="date"
            [value]="draftFrom()"
            (input)="draftFrom.set($any($event.target).value)"
          />
          <label for="audit-to">{{ 'audit.filter.to' | t }}</label>
          <input
            id="audit-to"
            type="date"
            [value]="draftTo()"
            (input)="draftTo.set($any($event.target).value)"
          />
          <button type="submit" class="btn btn-primary btn-sm">
            {{ 'audit.filter.apply' | t }}
          </button>
          <button type="button" class="btn btn-secondary btn-sm" (click)="reset()">
            {{ 'audit.filter.reset' | t }}
          </button>
        </div>
      </form>

      <app-error-banner [error]="error()" />

      @if (result(); as r) {
        @if (r.empty) {
          <p class="muted">{{ 'audit.empty' | t }}</p>
        } @else {
          <div class="card">
            <table class="table" [attr.aria-label]="'audit.table' | t">
              <caption class="sr-only">
                {{
                  'audit.table' | t
                }}
              </caption>
              <thead>
                <tr>
                  <th scope="col">{{ 'audit.col.time' | t }}</th>
                  <th scope="col">{{ 'audit.col.action' | t }}</th>
                  <th scope="col">{{ 'audit.col.actor' | t }}</th>
                  <th scope="col">{{ 'audit.col.address' | t }}</th>
                  <th scope="col">{{ 'audit.col.details' | t }}</th>
                </tr>
              </thead>
              <tbody>
                @for (e of r.content; track e.id) {
                  <tr>
                    <td>
                      <time [attr.datetime]="e.occurredAt">{{ e.occurredAt }}</time>
                    </td>
                    <td>{{ actionLabel(e.action) }}</td>
                    <td>{{ e.actor }}</td>
                    <td>{{ e.remoteAddress }}</td>
                    <td class="mono">{{ details(e) }}</td>
                  </tr>
                }
              </tbody>
            </table>
          </div>
        }
        <app-paginator [page]="r" (go)="goToPage($event)" />
      } @else if (!error()) {
        <p class="muted">{{ 'audit.loading' | t }}</p>
      }
    </section>
  `,
  styles: `
    .actions {
      display: flex;
      flex-wrap: wrap;
      gap: 4px 16px;
      border: 1px solid var(--border);
    }

    .check {
      display: inline-flex;
      gap: 6px;
      align-items: center;
    }

    .row {
      display: flex;
      flex-wrap: wrap;
      gap: 8px;
      align-items: center;
    }

    .sr-only {
      position: absolute;
      width: 1px;
      height: 1px;
      overflow: hidden;
      clip: rect(0 0 0 0);
      white-space: nowrap;
    }
  `,
})
export class AuditListPage {
  private readonly audit = inject(AuditService);
  private readonly i18n = inject(I18nService);

  readonly actionOptions = AUDIT_ACTIONS.map((value) => ({
    value: value as string,
    label: this.i18n.t(`audit.action.${value}`),
  }));

  readonly draftActions = signal<string[]>([]);
  readonly draftActor = signal('');
  readonly draftFrom = signal('');
  readonly draftTo = signal('');

  readonly result = signal<Page<AuditLogEntry> | null>(null);
  readonly error = signal<ApiError | null>(null);
  readonly verifying = signal(false);
  readonly verifyNotice = signal<'started' | 'running' | null>(null);
  readonly verifyError = signal<ApiError | null>(null);

  private filters: AuditQuery = {};

  constructor() {
    this.load(0);
  }

  actionLabel(action: string): string {
    const key = `audit.action.${action}`;
    const label = this.i18n.t(key);
    return label === key ? action : label;
  }

  details(e: AuditLogEntry): string {
    return formatDetails(e.details);
  }

  toggleAction(value: string, checked: boolean): void {
    this.draftActions.update((cur) =>
      checked ? (cur.includes(value) ? cur : [...cur, value]) : cur.filter((a) => a !== value),
    );
  }

  apply(event?: Event): void {
    event?.preventDefault();
    const actor = this.draftActor().trim();
    this.filters = {
      action: this.draftActions(),
      actor: actor || undefined,
      from: dateToRfc3339(this.draftFrom(), false),
      to: dateToRfc3339(this.draftTo(), true),
    };
    this.load(0);
  }

  reset(): void {
    this.draftActions.set([]);
    this.draftActor.set('');
    this.draftFrom.set('');
    this.draftTo.set('');
    this.filters = {};
    this.load(0);
  }

  goToPage(page: number): void {
    this.load(page);
  }

  verify(): void {
    this.verifying.set(true);
    this.verifyError.set(null);
    this.verifyNotice.set(null);
    this.audit.verify().subscribe({
      next: () => {
        this.verifying.set(false);
        this.verifyNotice.set('started');
      },
      error: (err: ApiError) => {
        this.verifying.set(false);
        if (err.code === 'AUDIT_VERIFY_ALREADY_RUNNING') this.verifyNotice.set('running');
        else this.verifyError.set(err);
      },
    });
  }

  private load(page: number): void {
    this.error.set(null);
    this.audit.list({ ...this.filters, page, size: PAGE_SIZE }).subscribe({
      next: (r) => this.result.set(r),
      error: (err: ApiError) => this.error.set(err),
    });
  }
}
