import {
  ChangeDetectionStrategy,
  Component,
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

import {
  CandidateProviderState,
  CandidatesRequest,
  CandidatesResponse,
  CoverUpdated,
  MetadataCandidate,
} from '../../core/api/metadata.types';
import { Book } from '../../core/api/types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { MetadataService } from '../../core/services/metadata.service';
import { CandidateDiff, buildRows, defaultTicks, requestFor } from './candidate-diff.component';
import { ConfidenceBadge } from './confidence-badge.component';

/** Literal keys so the catalog-coverage spec can see them. */
const STATUS_KEYS: Record<CandidateProviderState, string> = {
  OK: 'metadata.fetch.status.OK',
  NO_RESULTS: 'metadata.fetch.status.NO_RESULTS',
  UNAVAILABLE: 'metadata.fetch.status.UNAVAILABLE',
  DISABLED: 'metadata.fetch.status.DISABLED',
};

const PROVIDER_KEYS: Record<string, string> = {
  openlibrary: 'metadata.provider.openlibrary',
  googlebooks: 'metadata.provider.googlebooks',
};

const ERROR_KEYS: Record<string, string> = {
  VALIDATION_FAILED: 'metadata.fetch.error.VALIDATION_FAILED',
  PROVIDER_NOT_FOUND: 'metadata.error.PROVIDER_NOT_FOUND',
  BOOK_NOT_FOUND: 'metadata.error.BOOK_NOT_FOUND',
  FORBIDDEN: 'metadata.error.FORBIDDEN',
  COVER_FETCH_FAILED: 'metadata.error.COVER_FETCH_FAILED',
  COVER_INVALID_IMAGE: 'metadata.error.COVER_INVALID_IMAGE',
};

const FOCUSABLE =
  'button:not([disabled]), input:not([disabled]), [href], [tabindex]:not([tabindex="-1"])';

/**
 * Fetch metadata dialog (surface 3, pattern 5). Left: an editable query,
 * one status chip per provider and the scored candidate list (a listbox: arrow
 * keys move and select). Right: the side-by-side diff with a tick per
 * differing field. Apply sends `PUT ... source` for the ticked fields, then,
 * only after that succeeds, `cover/fetch {provider, externalId}` if the cover
 * is ticked.
 *
 * Modal: Tab is trapped, Escape closes, focus returns to the trigger.
 */
@Component({
  selector: 'app-fetch-dialog',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe, CandidateDiff, ConfidenceBadge],
  template: `
    <button
      #trigger
      type="button"
      class="btn btn-secondary"
      data-testid="fetch-open"
      aria-haspopup="dialog"
      (click)="open()"
    >
      {{ 'metadata.fetch.open' | t }}
    </button>

    @if (isOpen()) {
      <div class="scrim" (click)="onScrim($event)">
        <div
          #dialog
          class="card card-pad stack dialog"
          role="dialog"
          aria-modal="true"
          aria-labelledby="fetch-title"
          data-testid="fetch-dialog"
          (keydown)="onKeydown($event)"
        >
          <h2 id="fetch-title">{{ 'metadata.fetch.title' | t }}</h2>

          <div class="layout">
            <div class="stack left">
              <form class="stack" (submit)="search($event)" data-testid="fetch-form">
                <label class="field">
                  <span>{{ 'metadata.fetch.query.title' | t }}</span>
                  <input
                    class="input"
                    data-testid="query-title"
                    autocomplete="off"
                    [value]="qTitle()"
                    (input)="qTitle.set($any($event.target).value)"
                  />
                </label>
                <label class="field">
                  <span>{{ 'metadata.fetch.query.author' | t }}</span>
                  <input
                    class="input"
                    data-testid="query-author"
                    autocomplete="off"
                    [value]="qAuthor()"
                    (input)="qAuthor.set($any($event.target).value)"
                  />
                </label>
                <label class="field">
                  <span>{{ 'metadata.fetch.query.isbn' | t }}</span>
                  <input
                    class="input"
                    data-testid="query-isbn"
                    autocomplete="off"
                    inputmode="numeric"
                    [value]="qIsbn()"
                    (input)="qIsbn.set($any($event.target).value)"
                  />
                </label>
                <div class="row">
                  <button
                    type="submit"
                    class="btn btn-secondary"
                    data-testid="query-search"
                    [disabled]="searching() || applying()"
                  >
                    {{ (searching() ? 'metadata.fetch.searching' : 'metadata.fetch.search') | t }}
                  </button>
                </div>
              </form>

              @if (providers().length) {
                <ul class="providers" [attr.aria-label]="'metadata.fetch.providers' | t">
                  @for (p of providers(); track p.id) {
                    <li class="chip" [attr.data-testid]="'provider-' + p.id">
                      {{ providerName(p.id) }}: {{ statusKeys[p.status] | t }}
                    </li>
                  }
                </ul>
              }

              <p class="sr-only" role="status" aria-live="polite" data-testid="fetch-live">
                {{ live() }}
              </p>

              @if (candidates().length) {
                <ul
                  class="candidates"
                  role="listbox"
                  data-testid="candidate-list"
                  [attr.aria-label]="'metadata.fetch.candidates' | t"
                  (keydown)="onListKeydown($event)"
                >
                  @for (c of candidates(); track c.provider + ':' + c.externalId; let i = $index) {
                    <li
                      role="option"
                      class="candidate"
                      [id]="'candidate-' + i"
                      [attr.data-testid]="'candidate-' + i"
                      [attr.aria-selected]="selectedIndex() === i"
                      [attr.tabindex]="selectedIndex() === i ? 0 : -1"
                      [class.on]="selectedIndex() === i"
                      (click)="select(i)"
                    >
                      <span class="stack" style="gap: 2px">
                        <span class="serif">{{ c.metadata.title }}</span>
                        <span class="muted small">{{ summary(c) }}</span>
                      </span>
                      <app-confidence-badge [score]="c.matchScore" [describe]="false" />
                    </li>
                  }
                </ul>
              } @else if (loaded() && !searching()) {
                <p class="muted" data-testid="no-candidates">
                  {{ 'metadata.fetch.none' | t }}
                </p>
              }
            </div>

            <div class="stack right">
              @if (selected(); as c) {
                <p class="muted small" data-testid="selected-summary">
                  {{ providerName(c.provider) }} ·
                  <app-confidence-badge [score]="c.matchScore" />
                </p>
                <app-candidate-diff
                  [book]="book()"
                  [candidate]="c"
                  [(ticks)]="ticks"
                  [(coverTick)]="coverTick"
                />
              } @else {
                <p class="muted">{{ 'metadata.fetch.pick' | t }}</p>
              }
            </div>
          </div>

          <div
            class="banner banner-danger"
            role="alert"
            data-testid="fetch-error"
            [hidden]="!error()"
          >
            {{ error() }}
          </div>

          <div class="row" style="justify-content: flex-end">
            <button
              type="button"
              class="btn btn-ghost"
              data-testid="fetch-close"
              [disabled]="applying()"
              (click)="close()"
            >
              {{ 'metadata.cover.close' | t }}
            </button>
            <button
              type="button"
              class="btn btn-primary"
              data-testid="fetch-apply"
              [disabled]="!canApply()"
              (click)="apply()"
            >
              {{ (applying() ? 'metadata.fetch.applying' : 'metadata.fetch.apply') | t }}
            </button>
          </div>
        </div>
      </div>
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
      max-width: 980px;
      max-height: 100%;
      overflow: auto;
    }

    .layout {
      display: grid;
      grid-template-columns: minmax(240px, 320px) minmax(0, 1fr);
      gap: 24px;
      align-items: start;
    }

    .field {
      display: grid;
      gap: 4px;
    }

    .small {
      font-size: 13px;
      margin: 0;
    }

    .providers {
      display: flex;
      flex-wrap: wrap;
      gap: 6px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    .candidates {
      display: grid;
      gap: 6px;
      margin: 0;
      padding: 0;
      list-style: none;
    }

    .candidate {
      display: flex;
      gap: 8px;
      align-items: center;
      justify-content: space-between;
      padding: 8px 10px;
      border: 1px solid var(--border-strong);
      border-radius: var(--radius);
      cursor: pointer;
    }

    .candidate.on {
      border-color: var(--accent);
      background: var(--accent-soft);
    }

    .candidate:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }

    @media (width < 760px) {
      .layout {
        grid-template-columns: 1fr;
      }
    }
  `,
})
export class FetchDialog {
  readonly book = input.required<Book>();
  /** The PUT succeeded: the full updated book resource. */
  readonly applied = output<{ book: Book; provider: string }>();
  /** The provider cover was fetched (second request). */
  readonly coverApplied = output<{ result: CoverUpdated; provider: string }>();

  private readonly metadata = inject(MetadataService);
  private readonly i18n = inject(I18nService);
  private readonly injector = inject(Injector);

  private readonly trigger = viewChild.required<ElementRef<HTMLButtonElement>>('trigger');
  private readonly dialog = viewChild<ElementRef<HTMLElement>>('dialog');

  protected readonly statusKeys = STATUS_KEYS;

  readonly isOpen = signal(false);
  readonly searching = signal(false);
  readonly applying = signal(false);
  readonly loaded = signal(false);
  readonly error = signal<string | null>(null);
  readonly live = signal('');

  readonly qTitle = signal('');
  readonly qAuthor = signal('');
  readonly qIsbn = signal('');
  /** What the server last echoed; an unedited query is re-sent empty so stored ids still apply (A69). */
  private echoed = { title: '', author: '', isbn: '' };

  readonly providers = signal<CandidatesResponse['providers']>([]);
  readonly candidates = signal<MetadataCandidate[]>([]);
  readonly selectedIndex = signal(-1);
  readonly selected = computed(() => this.candidates()[this.selectedIndex()] ?? null);

  readonly ticks = signal<Record<string, boolean>>({});
  readonly coverTick = signal(false);

  readonly canApply = computed(() => {
    if (!this.selected() || this.applying() || this.searching()) return false;
    return this.coverTick() || Object.values(this.ticks()).some(Boolean);
  });

  providerName(id: string): string {
    return PROVIDER_KEYS[id] ? this.i18n.t(PROVIDER_KEYS[id]) : id;
  }

  summary(c: MetadataCandidate): string {
    const year = c.metadata.publishedDate?.slice(0, 4);
    return [
      (c.metadata.authors ?? []).join(', '),
      year,
      c.metadata.publisher,
      this.providerName(c.provider),
    ]
      .filter(Boolean)
      .join(' · ');
  }

  open(): void {
    this.isOpen.set(true);
    this.error.set(null);
    this.candidates.set([]);
    this.providers.set([]);
    this.selectedIndex.set(-1);
    this.loaded.set(false);
    this.live.set('');
    const m = this.book().metadata;
    this.echoed = { title: '', author: '', isbn: '' };
    this.qTitle.set(m.title);
    this.qAuthor.set(m.authors[0] ?? '');
    this.qIsbn.set(m.isbn13 ?? m.isbn10 ?? '');
    this.focusAfterRender(() => this.dialog()?.nativeElement.querySelector<HTMLElement>('input'));
    this.runSearch({});
  }

  close(): void {
    if (this.applying()) return;
    this.isOpen.set(false);
    this.focusAfterRender(() => this.trigger().nativeElement);
  }

  search(event?: Event): void {
    event?.preventDefault();
    if (this.searching() || this.applying()) return;
    const title = this.qTitle().trim();
    const author = this.qAuthor().trim();
    const isbn = this.qIsbn().trim();
    const edited =
      title !== this.echoed.title || author !== this.echoed.author || isbn !== this.echoed.isbn;
    const request: CandidatesRequest = {};
    if (edited) {
      if (title) request.title = title;
      if (author) request.author = author;
      if (isbn) request.isbn = isbn;
    }
    this.runSearch(request);
  }

  private runSearch(request: CandidatesRequest): void {
    this.searching.set(true);
    this.error.set(null);
    this.metadata.candidates(this.book().id, request).subscribe({
      next: (res) => {
        this.searching.set(false);
        this.loaded.set(true);
        this.providers.set(res.providers);
        this.candidates.set(res.candidates);
        // An unedited search echoes the server's effective query into the form.
        if (Object.keys(request).length === 0) {
          const q = res.query;
          if (q.title) this.qTitle.set(q.title);
          if (q.authors?.[0]) this.qAuthor.set(q.authors[0]);
          if (q.isbn) this.qIsbn.set(q.isbn);
        }
        this.echoed = {
          title: this.qTitle().trim(),
          author: this.qAuthor().trim(),
          isbn: this.qIsbn().trim(),
        };
        this.select(res.candidates.length ? 0 : -1);
        this.live.set(this.i18n.t('metadata.fetch.found', { count: res.candidates.length }));
      },
      error: (error: unknown) => {
        this.searching.set(false);
        this.loaded.set(true);
        this.error.set(this.messageFor(error));
      },
    });
  }

  select(index: number): void {
    this.selectedIndex.set(index);
    const c = this.candidates()[index];
    if (!c) {
      this.ticks.set({});
      this.coverTick.set(false);
      return;
    }
    const book = this.book();
    this.ticks.set(defaultTicks(buildRows(book.metadata, c)));
    // Pattern 5: tick the cover only when the book has none.
    this.coverTick.set(!!c.coverUrl && book.metadata.fieldSources.cover === null);
  }

  apply(): void {
    const c = this.selected();
    if (!c || !this.canApply()) return;
    const book = this.book();
    this.applying.set(true);
    this.error.set(null);
    const withCover = this.coverTick() && !!c.coverUrl;
    const request = {
      ...requestFor(c, this.ticks()),
      source: { provider: c.provider, externalId: c.externalId },
    };
    this.metadata.update(book.id, request).subscribe({
      next: (updated) => {
        this.applied.emit({ book: updated, provider: c.provider });
        if (!withCover) {
          this.finish();
          return;
        }
        this.metadata
          .fetchProviderCover(book.id, { provider: c.provider, externalId: c.externalId })
          .subscribe({
            next: (result) => {
              this.coverApplied.emit({ result, provider: c.provider });
              this.finish();
            },
            error: (error: unknown) => {
              // The fields are saved; only the cover failed. Say so and let the user retry it.
              this.applying.set(false);
              this.ticks.set({});
              this.coverTick.set(true);
              this.error.set(`${this.i18n.t('metadata.fetch.partial')} ${this.messageFor(error)}`);
            },
          });
      },
      error: (error: unknown) => {
        this.applying.set(false);
        this.error.set(this.messageFor(error));
      },
    });
  }

  private finish(): void {
    this.applying.set(false);
    this.close();
  }

  private messageFor(error: unknown): string {
    const code = (error as { code?: string } | null)?.code ?? '';
    return this.i18n.t(ERROR_KEYS[code] ?? 'metadata.fetch.error.generic');
  }

  onScrim(event: MouseEvent): void {
    if (event.target === event.currentTarget) this.close();
  }

  onKeydown(event: KeyboardEvent): void {
    if (event.key === 'Escape') {
      event.preventDefault();
      event.stopPropagation();
      this.close();
    } else if (event.key === 'Tab') {
      this.trapTab(event);
    }
  }

  /** Listbox keys: arrows/Home/End move and select; Enter/Space re-select the focused option. */
  onListKeydown(event: KeyboardEvent): void {
    const count = this.candidates().length;
    if (!count) return;
    const current = Math.max(0, this.selectedIndex());
    let next = current;
    switch (event.key) {
      case 'ArrowDown':
        next = Math.min(count - 1, current + 1);
        break;
      case 'ArrowUp':
        next = Math.max(0, current - 1);
        break;
      case 'Home':
        next = 0;
        break;
      case 'End':
        next = count - 1;
        break;
      case 'Enter':
      case ' ':
        event.preventDefault();
        this.select(current);
        return;
      default:
        return;
    }
    event.preventDefault();
    if (next !== this.selectedIndex()) this.select(next);
    this.focusAfterRender(() =>
      this.dialog()?.nativeElement.querySelector<HTMLElement>(`#candidate-${next}`),
    );
  }

  private trapTab(event: KeyboardEvent): void {
    const root = this.dialog()?.nativeElement;
    if (!root) return;
    const items = [...root.querySelectorAll<HTMLElement>(FOCUSABLE)].filter(
      (el) =>
        !el.hidden &&
        el.getAttribute('aria-hidden') !== 'true' &&
        el.getAttribute('tabindex') !== '-1',
    );
    if (items.length === 0) return;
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
