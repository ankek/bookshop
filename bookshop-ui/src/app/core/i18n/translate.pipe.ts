import { inject, Pipe, PipeTransform } from '@angular/core';

import { I18nService } from './i18n.service';

/** `{{ 'audit.title' | t }}` or `{{ 'watch.count' | t: { n: 3 } }}`. Impure so a locale change re-renders. */
@Pipe({ name: 't', pure: false })
export class TranslatePipe implements PipeTransform {
  private readonly i18n = inject(I18nService);

  transform(key: string, params?: Record<string, string | number>): string {
    return this.i18n.t(key, params);
  }
}
