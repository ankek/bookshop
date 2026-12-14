import {
  ChangeDetectionStrategy,
  Component,
  ElementRef,
  computed,
  effect,
  Injector,
  inject,
  input,
  output,
  signal,
  viewChild,
} from '@angular/core';
import { toObservable } from '@angular/core/rxjs-interop';
import { of } from 'rxjs';
import { catchError, switchMap } from 'rxjs/operators';

import { ApiError } from '../../core/api/api';
import { BookCopy } from '../../core/api/duplicates.types';
import { AuthService } from '../../core/auth/auth.service';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { DownloadService } from '../../core/services/download.service';
import { DuplicatesService } from '../../core/services/duplicates.service';
import { ErrorBanner } from '../../shared/components/error-banner';
import { BytesPipe } from '../../shared/pipes/bytes.pipe';

/** What changed: `keeper` means `keeperId` is now the visible copy and this book is hidden. */
export interface CopyChange {
  kind: 'keeper' | 'unhide';
  keeperId: number;
}

type CopyAction = { kind: 'keeper' | 'unhide'; copy: BookCopy };

/**
 * "Other copies" section of the book detail page: the hidden copies under a keeper.
 * Download needs CAN_DOWNLOAD and carries the keeper id; making a copy the kept one
 * and unhiding it need CAN_MANAGE_LIBRARY and a confirm (reversible, no typing).
 */
@Component({
  selector: 'app-other-copies',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe, BytesPipe, ErrorBanner],
  template: `
    @if (visible()) {
      <section class="stack" style="gap: 8px" aria-labelledby="other-copies-title">
        <h2 id="other-copies-title">{{ 'duplicates.copies.title' | t }}</h2>
        <p class="sr-only" role="status" aria-live="polite">{{ status() }}</p>
        <app-error-banner [error]="error()" />
        @if (copies(); as list) {
          <div class="card">
            <table class="table" data-testid="other-copies">
              <caption class="sr-only">
                {{
                  'duplicates.copies.title' | t
                }}
              </caption>
              <thead>
                <tr>
                  <th>{{ 'books.detail.col.name' | t }}</th>
                  <th>{{ 'duplicates.copies.col.format' | t }}</th>
                  <th>{{ 'duplicates.copies.col.size' | t }}</th>
                  <th>{{ 'duplicates.copies.col.source' | t }}</th>
                  <th></th>
                </tr>
              </thead>
              <tbody>
                @for (copy of list; track copy.bookId) {
                  <tr [attr.data-testid]="'copy-' + copy.bookId">
                    <td>{{ copy.title }}</td>
                    <td>{{ copy.fileType }}</td>
                    <td>{{ copy.sizeBytes | bytes }}</td>
                    <td>
                      <span class="row" style="flex-wrap: wrap; gap: 4px">
                        @if (copy.inArchive) {
                          <span class="chip" data-testid="copy-archive">{{
                            copy.archiveName
                              ? ('duplicates.copies.inArchive' | t: { archive: copy.archiveName })
                              : ('duplicates.copies.inArchive.unnamed' | t)
                          }}</span>
                        }
                        @if (copy.drm) {
                          <span class="chip chip-drm" data-testid="copy-drm">{{
                            'duplicates.copies.drm' | t
                          }}</span>
                        }
                      </span>
                    </td>
                    <td>
                      <span class="row" style="justify-content: flex-end; flex-wrap: wrap">
                        @if (canDownload() && copy.files.length > 0) {
                          <button
                            type="button"
                            class="btn btn-secondary btn-sm"
                            data-testid="copy-download"
                            [attr.aria-label]="
                              'duplicates.copies.download.label'
                                | t: { title: copy.title, format: copy.fileType }
                            "
                            (click)="download(copy)"
                          >
                            {{ 'duplicates.copies.download' | t }}
                          </button>
                        }
                        @if (canManage()) {
                          <button
                            type="button"
                            class="btn btn-secondary btn-sm"
                            data-testid="copy-make-keeper"
                            [attr.aria-label]="
                              'duplicates.copies.makeKeeper.label'
                                | t: { title: copy.title, format: copy.fileType }
                            "
                            (click)="ask('keeper', copy, $event)"
                          >
                            {{ 'duplicates.copies.makeKeeper' | t }}
                          </button>
                          <button
                            type="button"
                            class="btn btn-secondary btn-sm"
                            data-testid="copy-unhide"
                            [attr.aria-label]="
                              'duplicates.copies.unhide.label'
                                | t: { title: copy.title, format: copy.fileType }
                            "
                            (click)="ask('unhide', copy, $event)"
                          >
                            {{ 'duplicates.copies.unhide' | t }}
                          </button>
                        }
                      </span>
                    </td>
                  </tr>
                } @empty {
                  <tr>
                    <td colspan="5" class="muted">{{ 'duplicates.copies.empty' | t }}</td>
                  </tr>
                }
              </tbody>
            </table>
          </div>
        } @else if (!error()) {
          <p class="muted">{{ 'duplicates.copies.loading' | t }}</p>
        }
      </section>

      @if (pending(); as p) {
        <div
          class="scrim"
          role="dialog"
          aria-modal="true"
          aria-labelledby="copies-confirm-title"
          aria-describedby="copies-confirm-text"
          data-testid="copies-confirm"
          (keydown)="onDialogKey($event)"
        >
          <div class="card card-pad stack dialog">
            <h2 id="copies-confirm-title">
              {{
                (p.kind === 'keeper'
                  ? 'duplicates.copies.confirm.keeper.title'
                  : 'duplicates.copies.confirm.unhide.title'
                ) | t
              }}
            </h2>
            <p class="muted" id="copies-confirm-text">
              {{
                (p.kind === 'keeper'
                  ? 'duplicates.copies.confirm.keeper.text'
                  : 'duplicates.copies.confirm.unhide.text'
                ) | t: { title: p.copy.title, format: p.copy.fileType }
              }}
            </p>
            <div class="row" style="justify-content: flex-end">
              <button
                #cancelButton
                type="button"
                class="btn btn-secondary"
                data-testid="copies-confirm-cancel"
                (click)="cancel()"
              >
                {{ 'duplicates.copies.confirm.cancel' | t }}
              </button>
              <button
                #confirmButton
                type="button"
                class="btn btn-primary"
                data-testid="copies-confirm-ok"
                [disabled]="busy()"
                (click)="confirm()"
              >
                {{
                  (p.kind === 'keeper'
                    ? 'duplicates.copies.confirm.keeper.action'
                    : 'duplicates.copies.confirm.unhide.action'
                  ) | t
                }}
              </button>
            </div>
          </div>
        </div>
      }
    }
  `,
  styles: `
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
  `,
})
export class OtherCopies {
  /** The visible keeper whose hidden copies are listed. */
  readonly bookId = input.required<number>();
  /** Library of the keeper (the unhide route is library-scoped). */
  readonly libraryId = input.required<number>();
  /** `hiddenCopyCount` of the keeper; the section stays out of the page at 0. */
  readonly count = input<number>(0);
  /** A keeper change or an unhide altered the library: the page should refetch the book. */
  readonly changed = output<CopyChange>();

  /**
   * Resolved lazily: DuplicatesService pulls in the push connection, which a book
   * without hidden copies never needs.
   */
  private readonly injector = inject(Injector);
  private get duplicates(): DuplicatesService {
    return this.injector.get(DuplicatesService);
  }
  private readonly downloads = inject(DownloadService);
  private readonly auth = inject(AuthService);
  private readonly i18n = inject(I18nService);

  readonly error = signal<ApiError | null>(null);
  readonly status = signal('');
  readonly pending = signal<CopyAction | null>(null);
  readonly busy = signal(false);
  private readonly reloadTick = signal(0);
  private trigger: HTMLElement | null = null;

  private readonly cancelButton = viewChild<ElementRef<HTMLButtonElement>>('cancelButton');
  private readonly confirmButton = viewChild<ElementRef<HTMLButtonElement>>('confirmButton');

  readonly visible = computed(() => this.count() > 0);
  readonly canDownload = computed(() => this.auth.can('CAN_DOWNLOAD'));
  readonly canManage = computed(() => this.auth.can('CAN_MANAGE_LIBRARY'));

  private readonly copiesState = signal<BookCopy[] | null>(null);
  readonly copies = this.copiesState.asReadonly();

  constructor() {
    toObservable(
      computed(() => ({ id: this.bookId(), count: this.count(), tick: this.reloadTick() })),
    )
      .pipe(
        switchMap(({ id, count }) =>
          count > 0
            ? this.duplicates.copies(id).pipe(
                catchError((error: ApiError) => {
                  this.error.set(error);
                  return of(null);
                }),
              )
            : of(null),
        ),
      )
      .subscribe((items) => {
        if (items) this.error.set(null);
        this.copiesState.set(items);
      });

    // Focus moves into the dialog when it opens (the safe choice first).
    effect(() => {
      const cancel = this.cancelButton();
      if (this.pending() && cancel) cancel.nativeElement.focus();
    });
  }

  download(copy: BookCopy): void {
    const file = copy.files.find((f) => f.primary) ?? copy.files[0];
    if (!file) return;
    this.downloads.file(copy.bookId, file.id, file.fileName, this.bookId()).subscribe({
      error: (error: ApiError) => this.error.set(error),
    });
  }

  ask(kind: CopyAction['kind'], copy: BookCopy, event: Event): void {
    this.trigger = event.currentTarget as HTMLElement;
    this.pending.set({ kind, copy });
  }

  cancel(): void {
    this.pending.set(null);
    this.trigger?.focus();
  }

  confirm(): void {
    const action = this.pending();
    if (!action) return;
    this.busy.set(true);
    const request =
      action.kind === 'keeper'
        ? this.duplicates.setKeeper(action.copy.bookId)
        : this.duplicates.unhide(this.libraryId(), [action.copy.bookId]);
    request.subscribe({
      next: () => {
        this.busy.set(false);
        this.pending.set(null);
        this.status.set(
          this.i18n.t(
            action.kind === 'keeper'
              ? 'duplicates.copies.done.keeper'
              : 'duplicates.copies.done.unhide',
          ),
        );
        this.reloadTick.update((n) => n + 1);
        this.changed.emit({
          kind: action.kind,
          keeperId: action.kind === 'keeper' ? action.copy.bookId : this.bookId(),
        });
      },
      error: (error: ApiError) => {
        this.busy.set(false);
        this.pending.set(null);
        this.error.set(error);
        this.trigger?.focus();
      },
    });
  }

  /** Escape cancels; Tab cycles inside the dialog. */
  onDialogKey(event: KeyboardEvent): void {
    if (event.key === 'Escape') {
      event.preventDefault();
      this.cancel();
      return;
    }
    if (event.key !== 'Tab') return;
    const first = this.cancelButton()?.nativeElement;
    const last = this.confirmButton()?.nativeElement;
    if (!first || !last) return;
    const active = document.activeElement;
    if (event.shiftKey && active === first) {
      event.preventDefault();
      last.focus();
    } else if (!event.shiftKey && active === last) {
      event.preventDefault();
      first.focus();
    }
  }
}
