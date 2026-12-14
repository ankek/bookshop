import { inject } from '@angular/core';
import { CanActivateFn, Router } from '@angular/router';
import { map, of } from 'rxjs';
import { catchError } from 'rxjs/operators';

import { Permission } from '../api/types';
import { AuthService } from './auth.service';

/**
 * authGuard admits a signed-in user, restoring the session first on a cold
 * load — a page refresh has tokens in localStorage but no user in memory yet.
 */
export const authGuard: CanActivateFn = (_route, state) => {
  const auth = inject(AuthService);
  const router = inject(Router);

  if (auth.user()) return true;

  return auth.restore().pipe(
    map((user) => (user ? true : login(router, state.url))),
    catchError(() => of(login(router, state.url))),
  );
};

export const adminGuard: CanActivateFn = () => {
  const auth = inject(AuthService);
  const router = inject(Router);
  return auth.isAdmin() ? true : router.createUrlTree(['/books']);
};

/** Route-level capability gate, mirroring the server's permission middleware. */
export function permissionGuard(permission: Permission): CanActivateFn {
  return () => {
    const auth = inject(AuthService);
    const router = inject(Router);
    return auth.can(permission) ? true : router.createUrlTree(['/books']);
  };
}

/**
 * setupGuard sends a fresh installation to the setup screen and keeps a
 * completed one away from it.
 */
export const setupGuard: CanActivateFn = () => {
  const auth = inject(AuthService);
  const router = inject(Router);
  return auth.setupStatus().pipe(
    map((status) => (status.completed ? true : router.createUrlTree(['/setup']))),
    catchError(() => of(true)),
  );
};

export const setupPageGuard: CanActivateFn = () => {
  const auth = inject(AuthService);
  const router = inject(Router);
  return auth.setupStatus().pipe(
    map((status) => (status.completed ? router.createUrlTree(['/login']) : true)),
    catchError(() => of(true)),
  );
};

function login(router: Router, returnUrl: string) {
  return router.createUrlTree(['/login'], { queryParams: { returnUrl } });
}
