import { ChangeDetectionStrategy, Component, inject } from '@angular/core';

import { I18nService, LocaleId, SUPPORTED_LOCALES } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';

/** Language names are endonyms: shown in their own language, never translated. */
const ENDONYMS: Record<LocaleId, string> = { en: 'English', de: 'Deutsch' };

/**
 * Account section "Language": switches the UI language immediately.
 * Persistence (localStorage `bookshop.locale`, per browser) lives in `I18nService`.
 */
@Component({
  selector: 'app-language-section',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [TranslatePipe],
  template: `
    <div class="card card-pad stack" data-testid="language-section">
      <h2>{{ 'app.account.language.title' | t }}</h2>
      <div class="field">
        <label for="language-select">{{ 'app.account.language.label' | t }}</label>
        <select
          id="language-select"
          data-testid="language-select"
          [value]="i18n.locale()"
          (change)="onChange($event)"
        >
          @for (option of options; track option.id) {
            <option
              [value]="option.id"
              [selected]="option.id === i18n.locale()"
              [attr.lang]="option.id"
            >
              {{ option.name }}
            </option>
          }
        </select>
        <span class="hint">{{ 'app.account.language.hint' | t }}</span>
      </div>
      <p class="sr-only" role="status" aria-live="polite" data-testid="language-live">
        {{ 'app.account.language.changed' | t: { language: currentName() } }}
      </p>
    </div>
  `,
})
export class LanguageSection {
  protected readonly i18n = inject(I18nService);

  protected readonly options = SUPPORTED_LOCALES.map((id) => ({ id, name: ENDONYMS[id] }));

  protected currentName(): string {
    return ENDONYMS[this.i18n.locale()];
  }

  protected onChange(event: Event): void {
    this.i18n.setLocale((event.target as HTMLSelectElement).value as LocaleId);
  }
}
