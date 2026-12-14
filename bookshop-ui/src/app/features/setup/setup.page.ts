import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { FormsModule } from '@angular/forms';
import { Router } from '@angular/router';

import { ApiError } from '../../core/api/api';
import { AuthService } from '../../core/auth/auth.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { ErrorBanner } from '../../shared/components/error-banner';

/** First run: creates the administrator, then signs in as them (§6). */
@Component({
  selector: 'app-setup-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [FormsModule, ErrorBanner, TranslatePipe],
  template: `
    <div class="gate">
      <form class="card card-pad stack" (ngSubmit)="submit()">
        <header class="stack" style="gap: 4px">
          <h1>{{ 'app.setup.title' | t: { name: 'BookShop' } }}</h1>
          <p class="muted">
            {{ 'app.setup.intro' | t }}
          </p>
        </header>

        <app-error-banner [error]="error()" />

        <label class="field">
          <span>{{ 'app.setup.username' | t }}</span>
          <input
            name="username"
            autocomplete="username"
            required
            autofocus
            [(ngModel)]="username"
          />
        </label>

        <label class="field">
          <span
            >{{ 'app.setup.email' | t }}
            <span class="faint">{{ 'app.setup.optional' | t }}</span></span
          >
          <input type="email" name="email" autocomplete="email" [(ngModel)]="email" />
        </label>

        <label class="field">
          <span>{{ 'app.setup.password' | t }}</span>
          <input
            type="password"
            name="password"
            autocomplete="new-password"
            required
            [(ngModel)]="password"
          />
          <span class="hint">{{ 'app.setup.passwordHint' | t }}</span>
        </label>

        <label class="field">
          <span>{{ 'app.setup.confirm' | t }}</span>
          <input
            type="password"
            name="confirm"
            autocomplete="new-password"
            required
            [(ngModel)]="confirm"
          />
        </label>

        @if (mismatch()) {
          <div class="banner banner-warning">{{ 'app.setup.mismatch' | t }}</div>
        }

        <button class="btn btn-primary" type="submit" [disabled]="busy() || !valid()">
          {{ (busy() ? 'app.setup.submitting' : 'app.setup.submit') | t }}
        </button>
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
      max-width: 420px;
    }

    p {
      margin: 0;
    }
  `,
})
export class SetupPage {
  private readonly auth = inject(AuthService);
  private readonly router = inject(Router);

  username = '';
  email = '';
  password = '';
  confirm = '';

  readonly busy = signal(false);
  readonly error = signal<ApiError | null>(null);

  mismatch(): boolean {
    return this.confirm.length > 0 && this.password !== this.confirm;
  }

  valid(): boolean {
    return (
      this.username.trim().length > 0 && this.password.length >= 8 && this.password === this.confirm
    );
  }

  submit(): void {
    if (this.busy() || !this.valid()) return;
    this.busy.set(true);
    this.error.set(null);

    const email = this.email.trim() || null;
    this.auth.setup(this.username.trim(), this.password, email).subscribe({
      next: () => {
        this.busy.set(false);
        void this.router.navigate(['/libraries/new']);
      },
      error: (error: ApiError) => {
        this.busy.set(false);
        this.error.set(error);
      },
    });
  }
}
