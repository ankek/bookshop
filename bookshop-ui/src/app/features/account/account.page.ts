import { ChangeDetectionStrategy, Component, computed, inject, signal } from '@angular/core';
import { FormsModule } from '@angular/forms';

import { ApiError } from '../../core/api/api';
import { PERMISSIONS, Permission } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { UsersService } from '../../core/services/users.service';
import { ErrorBanner } from '../../shared/components/error-banner';
import { LanguageSection } from './language.section';
import { OpdsCatalogSection } from './opds-catalog.section';

@Component({
  selector: 'app-account-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [FormsModule, ErrorBanner, OpdsCatalogSection, LanguageSection, TranslatePipe],
  template: `
    <section class="stack form">
      <header class="stack" style="gap: 2px">
        <h1>{{ user()?.username }}</h1>
        <span class="muted">{{ (user()?.admin ? 'app.role.admin' : 'app.role.reader') | t }}</span>
      </header>

      <app-error-banner [error]="error()" />

      <form class="card card-pad stack" (ngSubmit)="changePassword()">
        <h2>{{ 'app.account.changePassword' | t }}</h2>
        <label class="field">
          <span>{{ 'app.account.currentPassword' | t }}</span>
          <input
            type="password"
            name="current"
            autocomplete="current-password"
            [(ngModel)]="currentPassword"
          />
        </label>
        <label class="field">
          <span>{{ 'app.account.newPassword' | t }}</span>
          <input
            type="password"
            name="next"
            autocomplete="new-password"
            [(ngModel)]="newPassword"
          />
          <span class="hint">{{ 'app.account.passwordHint' | t }}</span>
        </label>
        <div class="row">
          <button class="btn btn-primary" type="submit" [disabled]="busy() || !valid()">
            {{ (busy() ? 'app.account.saving' : 'app.account.changePassword') | t }}
          </button>
          @if (done()) {
            <span class="status status-ok">{{ 'app.account.passwordChanged' | t }}</span>
          }
        </div>
      </form>

      <div class="card card-pad stack">
        <h2>{{ 'app.account.capabilities' | t }}</h2>
        @if (user()?.admin) {
          <p class="muted" style="margin: 0">
            {{ 'app.account.adminAll' | t }}
          </p>
        } @else {
          <div class="perms">
            @for (permission of held(); track permission) {
              <span class="chip chip-accent">{{ label(permission) }}</span>
            } @empty {
              <span class="muted">{{ 'app.account.noCapabilities' | t }}</span>
            }
          </div>
        }
      </div>

      <app-language-section />

      <app-opds-catalog-section />
    </section>
  `,
  styles: `
    .form {
      max-width: 560px;
    }

    .perms {
      display: flex;
      flex-wrap: wrap;
      gap: 6px;
    }
  `,
})
export class AccountPage {
  private readonly auth = inject(AuthService);
  private readonly users = inject(UsersService);
  private readonly i18n = inject(I18nService);

  currentPassword = '';
  newPassword = '';

  readonly user = this.auth.user;
  readonly error = signal<ApiError | null>(null);
  readonly busy = signal(false);
  readonly done = signal(false);

  readonly held = computed(() => {
    const user = this.user();
    if (!user) return [] as Permission[];
    return PERMISSIONS.filter((permission) => user.permissions[permission]);
  });

  label(permission: Permission): string {
    return this.i18n.t(`app.permission.${permission}`);
  }

  valid(): boolean {
    return this.currentPassword.length > 0 && this.newPassword.length >= 8;
  }

  changePassword(): void {
    const user = this.user();
    if (!user || this.busy() || !this.valid()) return;
    this.busy.set(true);
    this.error.set(null);
    this.done.set(false);

    this.users
      .changePassword(user.id, {
        currentPassword: this.currentPassword,
        newPassword: this.newPassword,
      })
      .subscribe({
        next: () => {
          this.busy.set(false);
          this.done.set(true);
          this.currentPassword = '';
          this.newPassword = '';
        },
        error: (error: ApiError) => {
          this.busy.set(false);
          this.error.set(error);
        },
      });
  }
}
