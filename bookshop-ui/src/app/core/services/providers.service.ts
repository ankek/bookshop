import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';
import { map } from 'rxjs/operators';

import { Api } from '../api/api';
import { ProviderHealth } from '../api/metadata.types';

/**
 * Metadata provider health (`GET /metadata/providers`, ADMIN). Read-only: the provider
 * configuration itself travels in the settings resource (SettingsService).
 */
@Injectable({ providedIn: 'root' })
export class ProvidersService {
  private readonly api = inject(Api);

  /** Every provider's circuit state and 24 h counters. */
  status(): Observable<ProviderHealth[]> {
    return this.api
      .get<{ providers: ProviderHealth[] }>('/metadata/providers')
      .pipe(map((body) => body.providers));
  }

  /** One provider; an unknown id is `404 PROVIDER_NOT_FOUND`. */
  statusOf(id: string): Observable<ProviderHealth> {
    return this.api
      .get<{ providers: ProviderHealth[] }>('/metadata/providers', { id })
      .pipe(map((body) => body.providers[0]));
  }
}
