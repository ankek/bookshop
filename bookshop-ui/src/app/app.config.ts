import {
  ApplicationConfig,
  inject,
  provideAppInitializer,
  provideBrowserGlobalErrorListeners,
} from '@angular/core';
import { provideHttpClient, withInterceptors } from '@angular/common/http';
import { provideRouter, withComponentInputBinding, withInMemoryScrolling } from '@angular/router';
import { catchError, of } from 'rxjs';

import { AuthService } from './core/auth/auth.service';
import { authInterceptor } from './core/auth/auth.interceptor';
import { routes } from './app.routes';

export const appConfig: ApplicationConfig = {
  providers: [
    provideBrowserGlobalErrorListeners(),
    provideHttpClient(withInterceptors([authInterceptor])),
    // The public settings carry the server's name, which the shell and the
    // sign-in screen both render. Loading them only from the login page left
    // every cold load of an authenticated route falling back to the built-in
    // 'BookShop', so a renamed server showed its new name until the first
    // reload and its old one after. /settings/public is on the interceptor's
    // unauthenticated allowlist, so this runs before anyone signs in.
    provideAppInitializer(() =>
      inject(AuthService)
        .loadPublicSettings()
        .pipe(catchError(() => of(null))),
    ),
    provideRouter(
      routes,
      // Route parameters and `data` arrive as component inputs, which keeps
      // the pages free of ActivatedRoute plumbing.
      withComponentInputBinding(),
      withInMemoryScrolling({ scrollPositionRestoration: 'enabled' }),
    ),
  ],
};
