import {
  ChangeDetectionStrategy,
  Component,
  ElementRef,
  inject,
  signal,
  viewChild,
} from '@angular/core';

import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';

/** OPDS is served at the root of the host and signs in with the normal login. */
export const OPDS_PATH = '/opds/';

/**
 * Account section "OPDS catalog": the catalog URL to paste into a reader app.
 * Readers authenticate with the user's own username and password, so there is
 * nothing to create, list or revoke here.
 */
@Component({
  selector: 'app-opds-catalog-section',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    <div class="card card-pad stack" data-testid="opds-section">
      <h2>{{ 'opds.title' | t }}</h2>
      <div class="field">
        <label for="opds-url">{{ 'opds.url.label' | t }}</label>
        <div class="row">
          <input
            #urlInput
            id="opds-url"
            class="mono grow"
            type="text"
            readonly
            [value]="catalogUrl"
          />
          <button
            class="btn btn-secondary"
            type="button"
            [attr.aria-label]="'opds.url.copy.aria' | t"
            (click)="copyUrl()"
          >
            {{ 'opds.url.copy' | t }}
          </button>
        </div>
      </div>
      <p class="muted" style="margin: 0">{{ 'opds.login.hint' | t }}</p>
      <span class="sr-only" role="status" aria-live="polite">{{ announcement() }}</span>
    </div>
  `,
  styles: `
    .grow {
      flex: 1;
      min-width: 0;
    }
  `,
})
export class OpdsCatalogSection {
  private readonly i18n = inject(I18nService);
  private readonly urlInput = viewChild<ElementRef<HTMLInputElement>>('urlInput');

  readonly catalogUrl = location.origin + OPDS_PATH;
  readonly announcement = signal('');

  /** Clipboard API first; when it is unavailable or refused, select the URL so it can be copied by hand. */
  async copyUrl(): Promise<void> {
    try {
      await navigator.clipboard.writeText(this.catalogUrl);
      this.announcement.set(this.i18n.t('opds.url.copied'));
    } catch {
      const input = this.urlInput()?.nativeElement;
      input?.focus();
      input?.select();
      this.announcement.set(this.i18n.t('opds.url.copyFailed'));
    }
  }
}
