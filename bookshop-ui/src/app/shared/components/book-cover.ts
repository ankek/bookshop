import { Component, ChangeDetectionStrategy, computed, inject, input } from '@angular/core';
import { toSignal } from '@angular/core/rxjs-interop';
import { toObservable } from '@angular/core/rxjs-interop';
import { merge, of } from 'rxjs';
import { filter, switchMap } from 'rxjs/operators';

import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { CoverService } from '../../core/services/cover.service';

/**
 * BookCover renders a cover, falling back to the title's initials.
 *
 * The fallback is deliberately typographic rather than a generic placeholder
 * icon: a wall of identical grey rectangles is unscannable, whereas initials
 * on a tinted ground still tell books apart. The tint is derived from the id,
 * so a given book always looks the same.
 */
@Component({
  selector: 'app-book-cover',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    @if (url()) {
      <img [src]="url()" [alt]="'books.cover.alt' | t: { title: title() }" loading="lazy" />
    } @else {
      <span class="fallback" [style.--tint]="tint()" aria-hidden="true">{{ initials() }}</span>
    }
  `,
  styles: `
    :host {
      display: block;
      position: relative;
      overflow: hidden;
      border-radius: 6px;
      background: var(--surface-sunken);
      aspect-ratio: 2 / 3;
    }

    img {
      width: 100%;
      height: 100%;
      object-fit: cover;
      display: block;
    }

    .fallback {
      display: flex;
      align-items: center;
      justify-content: center;
      width: 100%;
      height: 100%;
      background: color-mix(in srgb, hsl(var(--tint) 45% 45%) 18%, var(--surface-sunken));
      color: color-mix(in srgb, hsl(var(--tint) 45% 40%) 85%, var(--ink));
      font-family: var(--font-serif);
      font-size: clamp(18px, 26cqw, 40px);
      letter-spacing: 0.04em;
      container-type: inline-size;
    }
  `,
})
export class BookCover {
  readonly bookId = input.required<number>();
  readonly title = input<string>('');

  private readonly covers = inject(CoverService);

  private readonly source = toSignal(
    toObservable(this.bookId).pipe(
      switchMap((id) =>
        merge(of(id), this.covers.invalidated$.pipe(filter((changed) => changed === id))).pipe(
          switchMap(() => this.covers.cover(id)),
        ),
      ),
    ),
    { initialValue: null },
  );

  readonly url = computed(() => this.source());

  readonly initials = computed(() => {
    const words = this.title().trim().split(/\s+/).filter(Boolean);
    if (words.length === 0) return '?';
    return words
      .slice(0, 2)
      .map((word) => word[0]?.toUpperCase() ?? '')
      .join('');
  });

  /** A stable hue per book: same book, same colour, across sessions. */
  readonly tint = computed(() => `${(this.bookId() * 47) % 360}`);
}
