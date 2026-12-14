import {
  ChangeDetectionStrategy,
  Component,
  ElementRef,
  inject,
  input,
  linkedSignal,
  output,
  signal,
} from '@angular/core';

import { ApiError } from '../../core/api/api';
import { ReadStatus } from '../../core/api/types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { BooksService } from '../../core/services/books.service';

export const READ_STATUSES: readonly ReadStatus[] = ['UNREAD', 'READING', 'READ'];

/**
 * Segmented control for the caller's own reading status.
 *
 * A radiogroup with roving tabindex: Tab enters/leaves the group once, arrow keys
 * move and select. The change is applied optimistically; on failure the previous
 * value is restored and the error is surfaced through `failed`.
 */
@Component({
  selector: 'app-read-status-control',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    <div class="segmented" role="radiogroup" [attr.aria-label]="'readstatus.group' | t">
      @for (option of options; track option) {
        <button
          type="button"
          role="radio"
          class="segment"
          [attr.data-status]="option"
          [attr.aria-checked]="current() === option"
          [attr.tabindex]="current() === option ? 0 : -1"
          [class.selected]="current() === option"
          (click)="select(option)"
          (keydown)="onKeydown($event, option)"
        >
          {{ 'readstatus.' + option | t }}
        </button>
      }
    </div>
    <span class="sr-only" role="status" aria-live="polite" data-testid="read-status-live">{{
      announcement()
    }}</span>
  `,
  styles: `
    .segmented {
      display: inline-flex;
      border: 1px solid var(--border-strong);
      border-radius: 8px;
      overflow: hidden;
      background: var(--surface);
    }

    .segment {
      padding: 6px 14px;
      border: 0;
      border-left: 1px solid var(--border);
      background: transparent;
      color: var(--ink-muted);
      font: inherit;
      font-size: 13px;
      cursor: pointer;
    }

    .segment:first-child {
      border-left: 0;
    }

    .segment:hover {
      background: var(--surface-hover);
    }

    .segment.selected {
      background: var(--accent);
      color: var(--accent-ink);
      font-weight: 600;
    }

    .segment:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: -3px;
      box-shadow: 0 0 0 2px var(--surface);
    }

    .segment.selected:focus-visible {
      outline-color: var(--accent-ink);
      box-shadow: none;
    }
  `,
})
export class ReadStatusControl {
  readonly bookId = input.required<number>();
  readonly status = input.required<ReadStatus>();
  readonly failed = output<ApiError>();
  readonly changed = output<ReadStatus>();

  private readonly books = inject(BooksService);
  private readonly i18n = inject(I18nService);
  private readonly host = inject<ElementRef<HTMLElement>>(ElementRef);

  readonly options = READ_STATUSES;
  readonly current = linkedSignal<ReadStatus>(() => this.status());
  readonly announcement = signal('');

  select(next: ReadStatus): void {
    const previous = this.current();
    if (next === previous) return;
    this.current.set(next);
    this.books.setReadStatus(this.bookId(), next).subscribe({
      next: (result) => {
        this.current.set(result.status);
        this.announcement.set(this.i18n.t(`readstatus.announce.${result.status}`));
        this.changed.emit(result.status);
      },
      error: (error: ApiError) => {
        this.current.set(previous);
        this.failed.emit(error);
      },
    });
  }

  onKeydown(event: KeyboardEvent, from: ReadStatus): void {
    const step =
      event.key === 'ArrowRight' || event.key === 'ArrowDown'
        ? 1
        : event.key === 'ArrowLeft' || event.key === 'ArrowUp'
          ? -1
          : 0;
    if (!step) return;
    event.preventDefault();
    const n = this.options.length;
    const target = this.options[(this.options.indexOf(from) + step + n) % n];
    this.select(target);
    this.host.nativeElement.querySelector<HTMLElement>(`[data-status="${target}"]`)?.focus();
  }
}
