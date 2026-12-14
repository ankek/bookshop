import { Injectable, Injector, computed, effect, inject, signal, untracked } from '@angular/core';
import { Router } from '@angular/router';
import { Observable, of, tap } from 'rxjs';
import { catchError, map, switchMap } from 'rxjs/operators';

import { Api } from '../api/api';
import { PushService } from '../push/push.service';
import { PushTopic } from '../push/push.types';
import { Permission, PublicSettings, SetupStatus, TokenResponse, User } from '../api/types';

const ACCESS_KEY = 'bookshop.accessToken';
const REFRESH_KEY = 'bookshop.refreshToken';

/**
 * AuthService owns the tokens and the current user.
 *
 * Tokens live in localStorage so a reload keeps the session — the access token
 * is short-lived (15 minutes) and the refresh token is revocable server-side,
 * which is what makes that acceptable. The alternative, keeping them in memory
 * only, logs the user out on every refresh for no real gain while an XSS could
 * read them from either place.
 */
@Injectable({ providedIn: 'root' })
export class AuthService {
  private readonly api = inject(Api);
  // PushService injects AuthService, so it is resolved lazily (after this
  // service is constructed) instead of with inject() in a field initializer.
  private readonly injector = inject(Injector);

  private readonly accessToken = signal<string | null>(read(ACCESS_KEY));
  private readonly refreshToken = signal<string | null>(read(REFRESH_KEY));
  private readonly currentUser = signal<User | null>(null);

  readonly user = this.currentUser.asReadonly();
  readonly isAuthenticated = computed(() => this.accessToken() !== null);
  readonly isAdmin = computed(() => this.currentUser()?.admin === true);

  /**
   * Why the last session ended without the user asking (e.g. the server's
   * revocation reason). The login screen can show it; also passed as the
   * `reason` query param on the redirect.
   */
  readonly signOutReason = signal<string | null>(null);

  /** The public settings the login screen needs before authenticating. */
  readonly settings = signal<PublicSettings | null>(null);

  constructor() {
    // Listens for server-side revocation while signed in. The push service is
    // fetched inside the effect, never in the constructor, to avoid the cycle.
    effect((onCleanup) => {
      if (!this.isAuthenticated()) return;
      const sub = untracked(() =>
        this.injector
          .get(PushService)
          .on<{ reason?: string }>(PushTopic.SessionRevoked)
          .subscribe((payload) => this.signOut('revoked', payload?.reason)),
      );
      onCleanup(() => sub.unsubscribe());
    });
  }

  token(): string | null {
    return this.accessToken();
  }

  /** An administrator implicitly holds every capability. */
  can(permission: Permission): boolean {
    const user = this.currentUser();
    if (!user) return false;
    return user.admin || user.permissions[permission] === true;
  }

  canSeeLibrary(libraryId: number): boolean {
    const user = this.currentUser();
    if (!user) return false;
    return user.admin || user.libraryIds.includes(libraryId);
  }

  loadPublicSettings(): Observable<PublicSettings> {
    return this.api
      .get<PublicSettings>('/settings/public')
      .pipe(tap((settings) => this.settings.set(settings)));
  }

  setupStatus(): Observable<SetupStatus> {
    return this.api.get<SetupStatus>('/setup/status');
  }

  /** First run. Creates the administrator, then signs in as them. */
  setup(username: string, password: string, email: string | null): Observable<User> {
    return this.api
      .post<void>('/setup', { username, password, email })
      .pipe(switchMap(() => this.login(username, password)));
  }

  login(username: string, password: string): Observable<User> {
    return this.api.post<TokenResponse>('/auth/login', { username, password }).pipe(
      tap((tokens) => {
        this.store(tokens);
        this.signOutReason.set(null);
      }),
      switchMap(() => this.loadCurrentUser()),
    );
  }

  /**
   * Exchanges the refresh token for a new pair.
   *
   * The server rotates on use (§12.3), so the response's refresh token replaces
   * the stored one; reusing the old one would fail.
   */
  refresh(): Observable<TokenResponse> {
    const token = this.refreshToken();
    if (!token) {
      return new Observable<TokenResponse>((subscriber) =>
        subscriber.error(new Error('no refresh token')),
      );
    }
    return this.api
      .post<TokenResponse>('/auth/refresh', { refreshToken: token })
      .pipe(tap((tokens) => this.store(tokens)));
  }

  loadCurrentUser(): Observable<User> {
    return this.api.get<User>('/auth/me').pipe(tap((user) => this.currentUser.set(user)));
  }

  /** Restores the session on boot, clearing it if the token no longer works. */
  restore(): Observable<User | null> {
    if (!this.accessToken()) return of(null);
    return this.loadCurrentUser().pipe(
      map((user): User | null => user),
      // A stored token that no longer verifies is not an error to show the
      // user; it is a session that ended.
      catchError(() => {
        this.clear();
        return of(null);
      }),
    );
  }

  logout(): Observable<void> {
    const token = this.refreshToken();
    this.clear();
    if (!token) return of(void 0);
    // Best effort: the local session is already gone either way, so a server
    // that cannot be reached must not keep the user staring at a signed-in UI.
    return this.api
      .post<void>('/auth/logout', { refreshToken: token })
      .pipe(catchError(() => of(void 0)));
  }

  /**
   * Ends the session locally without a server round trip (the server already
   * dropped it) and sends the user to the login screen with the reason.
   */
  signOut(cause: 'revoked', reason?: string): void {
    this.clear();
    const shown = reason?.trim() ? reason : cause;
    this.signOutReason.set(shown);
    void this.injector.get(Router).navigate(['/login'], { queryParams: { reason: shown } });
  }

  private store(tokens: TokenResponse): void {
    this.accessToken.set(tokens.accessToken);
    this.refreshToken.set(tokens.refreshToken);
    write(ACCESS_KEY, tokens.accessToken);
    write(REFRESH_KEY, tokens.refreshToken);
  }

  clear(): void {
    this.accessToken.set(null);
    this.refreshToken.set(null);
    this.currentUser.set(null);
    write(ACCESS_KEY, null);
    write(REFRESH_KEY, null);
  }
}

// localStorage throws in a private window with site data blocked, and the app
// must still work — just without a remembered session.
function read(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}

function write(key: string, value: string | null): void {
  try {
    if (value === null) localStorage.removeItem(key);
    else localStorage.setItem(key, value);
  } catch {
    /* session simply will not survive a reload */
  }
}
