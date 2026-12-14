import {
  ChangeDetectionStrategy,
  Component,
  ElementRef,
  OnDestroy,
  afterNextRender,
  inject,
  input,
  output,
  signal,
  Injector,
  viewChild,
} from '@angular/core';

import { CoverUpdated } from '../../core/api/metadata.types';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { MetadataService } from '../../core/services/metadata.service';
import { Observable } from 'rxjs';

export type CoverTab = 'upload' | 'url' | 'generate';

const TABS: readonly CoverTab[] = ['upload', 'url', 'generate'];

/** Mirrors the server (T020): JPEG/PNG/WebP, at most 10 MB. */
export const COVER_MAX_BYTES = 10 * 1024 * 1024;
export const COVER_URL_MAX = 2048;
const TYPES = ['image/jpeg', 'image/png', 'image/webp'];
const EXTENSIONS = /\.(jpe?g|png|webp)$/i;

/** Literal keys so the catalog-coverage spec can see them. */
const ERROR_KEYS: Record<string, string> = {
  COVER_INVALID_IMAGE: 'metadata.error.COVER_INVALID_IMAGE',
  COVER_FETCH_FAILED: 'metadata.error.COVER_FETCH_FAILED',
  COVER_URL_FORBIDDEN: 'metadata.error.COVER_URL_FORBIDDEN',
  BOOK_NOT_FOUND: 'metadata.error.BOOK_NOT_FOUND',
  FORBIDDEN: 'metadata.error.FORBIDDEN',
};

const FOCUSABLE =
  'button:not([disabled]), input:not([disabled]), [href], [tabindex]:not([tabindex="-1"])';

/**
 * Cover actions: a button that opens a modal dialog with three segments,
 * Upload (drop zone + file button, preview before commit), From URL, and
 * Generate (confirm step: the server has no preview-only endpoint).
 *
 * The dialog traps Tab, closes on Escape and returns focus to the trigger.
 * Each segment has its own `role="alert"` error region. On success the new
 * `CoverUpdated` is emitted; the host applies it without a reload.
 */
@Component({
  selector: 'app-cover-actions',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    <button
      #trigger
      type="button"
      class="btn btn-secondary"
      data-testid="cover-open"
      aria-haspopup="dialog"
      (click)="open()"
    >
      {{ 'metadata.cover.open' | t }}
    </button>

    @if (isOpen()) {
      <div class="scrim" (click)="onScrim($event)">
        <div
          #dialog
          class="card card-pad stack dialog"
          role="dialog"
          aria-modal="true"
          aria-labelledby="cover-title"
          data-testid="cover-dialog"
          (keydown)="onKeydown($event)"
        >
          <h2 id="cover-title">{{ 'metadata.cover.title' | t }}</h2>

          <div class="tabs" role="tablist" [attr.aria-label]="'metadata.cover.tabs' | t">
            @for (t of tabs; track t) {
              <button
                type="button"
                role="tab"
                class="tab"
                [id]="'cover-tab-' + t"
                [attr.data-testid]="'cover-tab-' + t"
                [attr.aria-selected]="tab() === t"
                [attr.aria-controls]="'cover-panel-' + t"
                [attr.tabindex]="tab() === t ? 0 : -1"
                [class.active]="tab() === t"
                (click)="select(t)"
              >
                {{ tabKeys[t] | t }}
              </button>
            }
          </div>

          <div
            class="stack panel"
            role="tabpanel"
            [id]="'cover-panel-' + tab()"
            [attr.aria-labelledby]="'cover-tab-' + tab()"
          >
            @switch (tab()) {
              @case ('upload') {
                @if (file()) {
                  @if (previewUrl(); as src) {
                    <img class="preview" [src]="src" [alt]="'metadata.cover.preview.alt' | t" />
                  }
                  <p class="muted">{{ file()?.name }}</p>
                  <p class="muted">{{ 'metadata.cover.lockNote' | t }}</p>
                  <div class="row">
                    <button
                      type="button"
                      class="btn btn-secondary"
                      data-testid="cover-clear"
                      [disabled]="busy()"
                      (click)="clearFile()"
                    >
                      {{ 'metadata.cover.upload.clear' | t }}
                    </button>
                    <button
                      type="button"
                      class="btn btn-primary"
                      data-testid="cover-upload-use"
                      [disabled]="busy()"
                      (click)="commitUpload()"
                    >
                      {{ (busy() ? 'metadata.cover.working' : 'metadata.cover.upload.use') | t }}
                    </button>
                  </div>
                } @else {
                  <div
                    class="drop"
                    [class.over]="dragging()"
                    data-testid="cover-drop"
                    (dragover)="onDragOver($event)"
                    (dragleave)="dragging.set(false)"
                    (drop)="onDrop($event)"
                  >
                    <p>{{ 'metadata.cover.upload.drop' | t }}</p>
                    <p class="muted">{{ 'metadata.cover.upload.or' | t }}</p>
                    <button
                      type="button"
                      class="btn btn-secondary"
                      data-testid="cover-choose"
                      (click)="picker.click()"
                    >
                      {{ 'metadata.cover.upload.choose' | t }}
                    </button>
                    <p class="muted hint">{{ 'metadata.cover.upload.hint' | t }}</p>
                  </div>
                }
                <input
                  #picker
                  class="sr-only"
                  type="file"
                  tabindex="-1"
                  aria-hidden="true"
                  accept="image/jpeg,image/png,image/webp"
                  data-testid="cover-file"
                  (change)="onFile($event)"
                />
              }
              @case ('url') {
                <label class="field" for="cover-url">
                  <span>{{ 'metadata.cover.url.label' | t }}</span>
                  <input
                    id="cover-url"
                    class="input"
                    type="url"
                    inputmode="url"
                    autocomplete="off"
                    spellcheck="false"
                    data-testid="cover-url"
                    aria-describedby="cover-url-hint"
                    [attr.aria-invalid]="errorFor('url') ? 'true' : null"
                    [value]="url()"
                    (input)="url.set($any($event.target).value)"
                    (keydown.enter)="commitUrl($event)"
                  />
                </label>
                <p id="cover-url-hint" class="muted hint">{{ 'metadata.cover.url.hint' | t }}</p>
                <p class="muted">{{ 'metadata.cover.lockNote' | t }}</p>
                <div class="row" style="justify-content: flex-end">
                  <button
                    type="button"
                    class="btn btn-primary"
                    data-testid="cover-url-fetch"
                    [disabled]="busy()"
                    (click)="commitUrl()"
                  >
                    {{ (busy() ? 'metadata.cover.working' : 'metadata.cover.url.fetch') | t }}
                  </button>
                </div>
              }
              @case ('generate') {
                <p>{{ 'metadata.cover.generate.body' | t }}</p>
                <p class="muted">{{ 'metadata.cover.generate.confirm' | t }}</p>
                <p class="muted">{{ 'metadata.cover.lockNote' | t }}</p>
                <div class="row" style="justify-content: flex-end">
                  <button
                    type="button"
                    class="btn btn-primary"
                    data-testid="cover-generate-use"
                    [disabled]="busy()"
                    (click)="commitGenerate()"
                  >
                    {{ (busy() ? 'metadata.cover.working' : 'metadata.cover.generate.use') | t }}
                  </button>
                </div>
              }
            }

            <div
              class="banner banner-danger"
              role="alert"
              [attr.data-testid]="'cover-error-' + tab()"
              [hidden]="!errorFor(tab())"
            >
              {{ errorFor(tab()) }}
            </div>
          </div>

          <div class="row" style="justify-content: flex-end">
            <button
              type="button"
              class="btn btn-ghost"
              data-testid="cover-close"
              [disabled]="busy()"
              (click)="close()"
            >
              {{ 'metadata.cover.close' | t }}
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
      max-width: 480px;
      max-height: 100%;
      overflow: auto;
    }

    .tabs {
      display: flex;
      gap: 4px;
      border-bottom: 1px solid var(--border-strong);
    }

    .tab {
      padding: 8px 12px;
      border: 0;
      border-bottom: 2px solid transparent;
      background: none;
      color: var(--ink-muted);
      cursor: pointer;
    }

    .tab.active {
      border-bottom-color: var(--accent);
      color: var(--ink);
      font-weight: 600;
    }

    .tab:focus-visible {
      outline: 2px solid var(--accent);
      outline-offset: -2px;
    }

    .drop {
      display: grid;
      gap: 4px;
      justify-items: center;
      padding: 24px;
      border: 2px dashed var(--border-strong);
      border-radius: var(--radius);
      text-align: center;
    }

    .drop.over {
      border-color: var(--accent);
      background: var(--accent-soft);
    }

    .drop p {
      margin: 0;
    }

    .preview {
      max-width: 160px;
      max-height: 240px;
      border-radius: 6px;
      object-fit: contain;
      align-self: center;
    }

    .field {
      display: grid;
      gap: 4px;
    }

    .hint {
      font-size: 13px;
      margin: 0;
    }
  `,
})
export class CoverActions implements OnDestroy {
  readonly bookId = input.required<number>();
  /** Emitted after the server accepted a new cover; the host applies it without reload. */
  readonly changed = output<CoverUpdated>();

  private readonly metadata = inject(MetadataService);
  private readonly i18n = inject(I18nService);
  private readonly injector = inject(Injector);

  private readonly trigger = viewChild.required<ElementRef<HTMLButtonElement>>('trigger');
  private readonly dialog = viewChild<ElementRef<HTMLElement>>('dialog');

  protected readonly tabs = TABS;
  protected readonly tabKeys: Record<CoverTab, string> = {
    upload: 'metadata.cover.tab.upload',
    url: 'metadata.cover.tab.url',
    generate: 'metadata.cover.tab.generate',
  };

  readonly isOpen = signal(false);
  readonly tab = signal<CoverTab>('upload');
  readonly busy = signal(false);
  readonly dragging = signal(false);
  readonly url = signal('');
  readonly file = signal<File | null>(null);
  readonly previewUrl = signal<string | null>(null);
  private readonly errors = signal<Record<CoverTab, string | null>>({
    upload: null,
    url: null,
    generate: null,
  });

  errorFor(tab: CoverTab): string | null {
    return this.errors()[tab];
  }

  open(): void {
    this.reset();
    this.isOpen.set(true);
    this.focusAfterRender(() =>
      this.dialog()?.nativeElement.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]'),
    );
  }

  close(): void {
    if (this.busy()) return;
    this.isOpen.set(false);
    this.reset();
    this.focusAfterRender(() => this.trigger().nativeElement);
  }

  select(tab: CoverTab): void {
    this.tab.set(tab);
  }

  onScrim(event: MouseEvent): void {
    if (event.target === event.currentTarget) this.close();
  }

  onKeydown(event: KeyboardEvent): void {
    if (event.key === 'Escape') {
      event.preventDefault();
      event.stopPropagation();
      this.close();
      return;
    }
    const target = event.target as HTMLElement;
    if (event.key === 'Tab') {
      this.trapTab(event);
    } else if (target.getAttribute('role') === 'tab') {
      this.moveTab(event);
    }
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

  private moveTab(event: KeyboardEvent): void {
    const index = TABS.indexOf(this.tab());
    let next = index;
    switch (event.key) {
      case 'ArrowRight':
        next = (index + 1) % TABS.length;
        break;
      case 'ArrowLeft':
        next = (index - 1 + TABS.length) % TABS.length;
        break;
      case 'Home':
        next = 0;
        break;
      case 'End':
        next = TABS.length - 1;
        break;
      default:
        return;
    }
    event.preventDefault();
    this.select(TABS[next]);
    this.focusAfterRender(() =>
      this.dialog()?.nativeElement.querySelector<HTMLElement>(`#cover-tab-${TABS[next]}`),
    );
  }

  onDragOver(event: DragEvent): void {
    event.preventDefault();
    this.dragging.set(true);
  }

  onDrop(event: DragEvent): void {
    event.preventDefault();
    this.dragging.set(false);
    const file = event.dataTransfer?.files?.[0];
    if (file) this.pick(file);
  }

  onFile(event: Event): void {
    const input = event.target as HTMLInputElement;
    const file = input.files?.[0];
    input.value = '';
    if (file) this.pick(file);
  }

  /** Client-side pre-check mirroring the server; the server still decides. */
  private pick(file: File): void {
    this.setError('upload', null);
    if (!TYPES.includes(file.type) && !(file.type === '' && EXTENSIONS.test(file.name))) {
      this.setError('upload', this.i18n.t('metadata.cover.error.type'));
      return;
    }
    if (file.size > COVER_MAX_BYTES) {
      this.setError('upload', this.i18n.t('metadata.cover.error.size'));
      return;
    }
    this.revokePreview();
    this.file.set(file);
    this.previewUrl.set(this.objectUrl(file));
    this.focusAfterRender(() =>
      this.dialog()?.nativeElement.querySelector<HTMLElement>('[data-testid="cover-upload-use"]'),
    );
  }

  clearFile(): void {
    this.revokePreview();
    this.file.set(null);
    this.previewUrl.set(null);
    this.setError('upload', null);
    this.focusAfterRender(() =>
      this.dialog()?.nativeElement.querySelector<HTMLElement>('[data-testid="cover-choose"]'),
    );
  }

  commitUpload(): void {
    const file = this.file();
    if (file) this.run('upload', this.metadata.uploadCover(this.bookId(), file));
  }

  commitUrl(event?: Event): void {
    event?.preventDefault();
    const value = this.url().trim();
    if (!/^https?:\/\/\S+$/i.test(value)) {
      this.setError('url', this.i18n.t('metadata.cover.error.url'));
      return;
    }
    if (value.length > COVER_URL_MAX) {
      this.setError('url', this.i18n.t('metadata.cover.error.urlLength'));
      return;
    }
    this.run('url', this.metadata.fetchCover(this.bookId(), value));
  }

  commitGenerate(): void {
    this.run('generate', this.metadata.generateCover(this.bookId()));
  }

  private run(tab: CoverTab, request: Observable<CoverUpdated>): void {
    if (this.busy()) return;
    this.busy.set(true);
    this.setError(tab, null);
    request.subscribe({
      next: (result) => {
        this.busy.set(false);
        this.close();
        this.changed.emit(result);
      },
      error: (error: unknown) => {
        this.busy.set(false);
        const code = (error as { code?: string } | null)?.code ?? '';
        const key = ERROR_KEYS[code] ?? 'metadata.error.cover.generic';
        this.setError(tab, this.i18n.t(key));
      },
    });
  }

  private setError(tab: CoverTab, message: string | null): void {
    this.errors.update((all) => ({ ...all, [tab]: message }));
  }

  private reset(): void {
    this.revokePreview();
    this.file.set(null);
    this.previewUrl.set(null);
    this.url.set('');
    this.tab.set('upload');
    this.dragging.set(false);
    this.errors.set({ upload: null, url: null, generate: null });
  }

  private objectUrl(file: File): string | null {
    try {
      return typeof URL.createObjectURL === 'function' ? URL.createObjectURL(file) : null;
    } catch {
      return null;
    }
  }

  private revokePreview(): void {
    const url = this.previewUrl();
    if (url && typeof URL.revokeObjectURL === 'function') URL.revokeObjectURL(url);
  }

  private focusAfterRender(find: () => HTMLElement | null | undefined): void {
    afterNextRender(() => find()?.focus(), { injector: this.injector });
  }

  ngOnDestroy(): void {
    this.revokePreview();
  }
}
