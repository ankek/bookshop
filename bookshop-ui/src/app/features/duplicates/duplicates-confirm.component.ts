import {
  ChangeDetectionStrategy,
  Component,
  DestroyRef,
  ElementRef,
  afterNextRender,
  computed,
  inject,
  input,
  output,
  viewChild,
} from '@angular/core';

import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';

/** One group the confirmation will hide copies in. */
export interface DuplicatesConfirmEntry {
  title: string;
  hideCount: number;
}

const FOCUSABLE =
  'button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [href], [tabindex]:not([tabindex="-1"])';

/** Entries listed before the rest collapse into "and N more groups". */
const LISTED = 8;

/**
 * Confirm dialog for a bulk hide. States the number of books and groups, lists
 * the affected groups, says the action is reversible and never asks for typing.
 * Focus moves in on open (the safe Cancel button), Tab is trapped, Escape
 * cancels, and focus returns to whatever opened it when the dialog goes away.
 */
@Component({
  selector: 'app-duplicates-confirm',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    <div class="scrim" (click)="onScrim($event)">
      <div
        #dialog
        class="card card-pad stack dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby="dup-confirm-title"
        aria-describedby="dup-confirm-body"
        data-testid="confirm-dialog"
        (keydown)="onKeydown($event)"
      >
        <h2 id="dup-confirm-title" data-testid="confirm-title">{{ title() }}</h2>
        <p id="dup-confirm-body" class="muted">{{ 'duplicates.confirm.body' | t }}</p>
        <ul class="list" data-testid="confirm-list">
          @for (e of listed(); track $index) {
            <li>{{ line(e) }}</li>
          }
          @if (more() > 0) {
            <li class="muted">{{ 'duplicates.confirm.more' | t: { n: more() } }}</li>
          }
        </ul>
        <div class="row actions">
          <button
            #cancelButton
            type="button"
            class="btn btn-secondary"
            data-testid="confirm-cancel"
            (click)="cancelled.emit()"
          >
            {{ 'duplicates.confirm.cancel' | t }}
          </button>
          <button
            type="button"
            class="btn btn-primary"
            data-testid="confirm-submit"
            (click)="confirmed.emit()"
          >
            {{ 'duplicates.confirm.submit' | t }}
          </button>
        </div>
      </div>
    </div>
  `,
  styles: `
    :host {
      display: contents;
    }

    .scrim {
      display: grid;
      position: fixed;
      z-index: 30;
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

    .list {
      margin: 0;
      padding-left: 20px;
    }

    .actions {
      justify-content: flex-end;
      gap: 8px;
    }

    :focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: 2px;
    }
  `,
})
export class DuplicatesConfirm {
  /** Every group that would be hidden into. */
  readonly entries = input.required<readonly DuplicatesConfirmEntry[]>();

  readonly confirmed = output<void>();
  readonly cancelled = output<void>();

  private readonly i18n = inject(I18nService);
  private readonly dialog = viewChild.required<ElementRef<HTMLElement>>('dialog');
  private readonly cancelButton = viewChild.required<ElementRef<HTMLButtonElement>>('cancelButton');
  private readonly opener =
    document.activeElement instanceof HTMLElement ? document.activeElement : null;

  readonly books = computed(() => this.entries().reduce((n, e) => n + e.hideCount, 0));
  readonly listed = computed(() => this.entries().slice(0, LISTED));
  readonly more = computed(() => Math.max(0, this.entries().length - LISTED));

  readonly title = computed(() =>
    this.i18n.t('duplicates.confirm.title', {
      books: this.count('duplicates.books', this.books()),
      groups: this.count('duplicates.groups', this.entries().length),
    }),
  );

  constructor() {
    afterNextRender(() => this.cancelButton().nativeElement.focus());
    inject(DestroyRef).onDestroy(() => {
      if (this.opener?.isConnected) this.opener.focus();
    });
  }

  protected line(e: DuplicatesConfirmEntry): string {
    return this.i18n.t('duplicates.confirm.entry', {
      title: e.title,
      books: this.count('duplicates.books', e.hideCount),
    });
  }

  protected onKeydown(event: KeyboardEvent): void {
    if (event.key === 'Escape') {
      event.preventDefault();
      event.stopPropagation();
      this.cancelled.emit();
    } else if (event.key === 'Tab') {
      const items = [...this.dialog().nativeElement.querySelectorAll<HTMLElement>(FOCUSABLE)];
      if (items.length === 0) return;
      const first = items[0];
      const last = items[items.length - 1];
      const active = document.activeElement;
      if (event.shiftKey && (active === first || !this.dialog().nativeElement.contains(active))) {
        event.preventDefault();
        last.focus();
      } else if (
        !event.shiftKey &&
        (active === last || !this.dialog().nativeElement.contains(active))
      ) {
        event.preventDefault();
        first.focus();
      }
    }
  }

  protected onScrim(event: MouseEvent): void {
    if (event.target === event.currentTarget) this.cancelled.emit();
  }

  private count(base: string, n: number): string {
    return n === 1 ? this.i18n.t(`${base}.one`) : this.i18n.t(`${base}.other`, { n });
  }
}
