import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';

import { Api } from '../api/api';
import { AppSettings, UpdateSettingsRequest } from '../api/types';

/**
 * The administrator settings resource (§7.6).
 *
 * Distinct from AuthService.loadPublicSettings, which reads the unauthenticated
 * subset the sign-in screen needs. This one requires an administrator and
 * carries the deployment's content roots and safe-mode state.
 */
@Injectable({ providedIn: 'root' })
export class SettingsService {
  private readonly api = inject(Api);

  get(): Observable<AppSettings> {
    return this.api.get<AppSettings>('/settings');
  }

  /**
   * Sends only the fields being changed. The server merges onto a fresh read,
   * so omitting a field is "leave it alone" rather than "set it to empty".
   */
  update(body: UpdateSettingsRequest): Observable<AppSettings> {
    return this.api.put<AppSettings>('/settings', body);
  }
}
