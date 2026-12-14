import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { FormsModule } from '@angular/forms';
import { ActivatedRoute, Router } from '@angular/router';

import { ApiError } from '../../core/api/api';
import { AuthService } from '../../core/auth/auth.service';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { ErrorBanner } from '../../shared/components/error-banner';

@Component({
  selector: 'app-login-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [FormsModule, ErrorBanner, TranslatePipe],
  template: `
    <div class="gate">
      <form class="card card-pad stack" (ngSubmit)="submit()">
        <header class="stack" style="gap: 4px">
          <span class="mark" aria-hidden="true">B</span>
          <h1>{{ appName() }}</h1>
          <p class="muted">{{ 'app.login.subtitle' | t }}</p>
          <p class="hint server" data-testid="login-server">
            {{ 'app.login.server' | t: { name: appName(), host: host } }}
          </p>
        </header>

        @if (notice(); as text) {
          <div class="banner banner-info" role="status">{{ text }}</div>
        }

        <app-error-banner [error]="error()" />

        <label class="field">
          <span>{{ 'app.login.username' | t }}</span>
          <input
            name="username"
            autocomplete="username"
            required
            autofocus
            [(ngModel)]="username"
          />
        </label>

        <label class="field">
          <span>{{ 'app.login.password' | t }}</span>
          <input
            type="password"
            name="password"
            autocomplete="current-password"
            required
            [(ngModel)]="password"
          />
        </label>

        <button class="btn btn-primary" type="submit" [disabled]="busy() || !filled()">
          {{ (busy() ? 'app.login.submitting' : 'app.login.submit') | t }}
        </button>

        <p class="hint">
          {{ 'app.login.hint' | t }}
        </p>
      </form>
    </div>
  `,
  styles: `
    .gate {
      display: grid;
      min-height: 100vh;
      padding: 24px;
      background: var(--paper);
      place-items: center;
    }

    form {
      width: 100%;
      max-width: 380px;
    }

    .mark {
      display: grid;
      width: 34px;
      height: 34px;
      margin-bottom: 6px;
      border-radius: 8px;
      background: var(--accent);
      color: #fff;
      font-family: var(--font-serif);
      font-size: 19px;
      place-items: center;
    }

    p {
      margin: 0;
    }
  `,
})
export class LoginPage {
  private readonly auth = inject(AuthService);
  private readonly router = inject(Router);
  private readonly route = inject(ActivatedRoute);
  private readonly i18n = inject(I18nService);

  readonly host = window.location.host;
  username = '';
  password = '';

  readonly busy = signal(false);
  readonly error = signal<ApiError | null>(null);
  readonly appName = computed(() => this.auth.settings()?.appName ?? 'BookShop');

  /** Why the previous session ended (e.g. revoked), from AuthService or the redirect's query param. */
  readonly notice = computed(() => {
    const reason = this.auth.signOutReason() ?? this.route.snapshot.queryParamMap.get('reason');
    if (!reason) return null;
    // 'revoked' is the cause code used when the server gave no reason text.
    return reason === 'revoked'
      ? this.i18n.t('auth.sessionRevokedGeneric')
      : this.i18n.t('auth.sessionRevoked', { reason });
  });

  constructor() {
    this.auth.loadPublicSettings().subscribe({ error: () => undefined });
  }

  filled(): boolean {
    return this.username.trim().length > 0 && this.password.length > 0;
  }

  submit(): void {
    if (this.busy() || !this.filled()) return;
    this.busy.set(true);
    this.error.set(null);

    this.auth.login(this.username.trim(), this.password).subscribe({
      next: () => {
        this.busy.set(false);
        const returnUrl = this.route.snapshot.queryParamMap.get('returnUrl') ?? '/books';
        void this.router.navigateByUrl(returnUrl);
      },
      error: (error: ApiError) => {
        this.busy.set(false);
        // The server does not say whether the username or the password was
        // wrong (§12.4); neither does this screen.
        this.error.set(error);
      },
    });
  }
}
