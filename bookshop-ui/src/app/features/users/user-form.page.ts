import { ChangeDetectionStrategy, Component, computed, inject, input, signal } from '@angular/core';
import { takeUntilDestroyed, toObservable } from '@angular/core/rxjs-interop';
import { FormsModule } from '@angular/forms';
import { Router, RouterLink } from '@angular/router';
import { EMPTY, Observable, of } from 'rxjs';
import { catchError, switchMap } from 'rxjs/operators';

import { ApiError } from '../../core/api/api';
import {
  ACTIVE_PERMISSIONS,
  CreateUserRequest,
  Library,
  PERMISSIONS,
  Permission,
} from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { UsersService } from '../../core/services/users.service';
import { ErrorBanner } from '../../shared/components/error-banner';

@Component({
  selector: 'app-user-form-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [FormsModule, RouterLink, ErrorBanner, TranslatePipe],
  template: `
    <section class="stack form">
      <header class="stack" style="gap: 2px">
        <a class="faint" routerLink="/users">{{ 'app.userForm.back' | t }}</a>
        <h1>{{ isNew() ? ('app.userForm.addTitle' | t) : username }}</h1>
      </header>

      <app-error-banner [error]="error()" />

      <form class="card card-pad stack" (ngSubmit)="save()">
        @if (isNew()) {
          <label class="field">
            <span>{{ 'app.userForm.username' | t }}</span>
            <input name="username" required autofocus [(ngModel)]="username" />
            <span class="hint">{{ 'app.userForm.usernameHint' | t: { a: 'Ada', b: 'ada' } }}</span>
          </label>

          <label class="field">
            <span>{{ 'app.userForm.password' | t }}</span>
            <input
              type="password"
              name="password"
              autocomplete="new-password"
              required
              [(ngModel)]="password"
            />
          </label>
        }

        <label class="field">
          <span
            >{{ 'app.userForm.email' | t }}
            <span class="faint">{{ 'app.userForm.optional' | t }}</span></span
          >
          <input type="email" name="email" [(ngModel)]="email" />
        </label>

        <label class="checkbox">
          <input
            type="checkbox"
            [checked]="admin()"
            (change)="admin.set($any($event.target).checked)"
          />
          <span>
            <strong>{{ 'app.userForm.admin' | t }}</strong>
            <span class="hint">{{ 'app.userForm.adminHint' | t }}</span>
          </span>
        </label>

        @if (!admin()) {
          <div class="field">
            <span class="label">{{ 'app.userForm.capabilities' | t }}</span>
            <div class="perms">
              @for (permission of permissions; track permission) {
                <label class="checkbox" [class.inactive]="!isActive(permission)">
                  <input
                    type="checkbox"
                    [checked]="has(permission)"
                    (change)="toggle(permission, $any($event.target).checked)"
                  />
                  <span>
                    {{ label(permission) }}
                    @if (!isActive(permission)) {
                      <span class="faint"> {{ 'app.userForm.noScreen' | t }}</span>
                    }
                  </span>
                </label>
              }
            </div>
            <span class="hint">
              {{ 'app.userForm.noScreenHint' | t }}
            </span>
          </div>

          <div class="field">
            <span class="label">{{ 'app.userForm.libraries' | t }}</span>
            @for (library of libraries(); track library.id) {
              <label class="checkbox">
                <input
                  type="checkbox"
                  [checked]="libraryIds().includes(library.id)"
                  (change)="toggleLibrary(library.id, $any($event.target).checked)"
                />
                <span>{{ library.name }}</span>
              </label>
            } @empty {
              <span class="hint">{{ 'app.userForm.noLibraries' | t }}</span>
            }
            <span class="hint">{{ 'app.userForm.librariesHint' | t }}</span>
          </div>
        }

        <div class="row">
          <button class="btn btn-primary" type="submit" [disabled]="busy() || !valid()">
            {{
              (busy()
                ? 'app.userForm.saving'
                : isNew()
                  ? 'app.userForm.create'
                  : 'app.userForm.save'
              ) | t
            }}
          </button>
          <a class="btn btn-ghost" routerLink="/users">{{ 'app.userForm.cancel' | t }}</a>
        </div>
      </form>

      @if (!isNew()) {
        <form class="card card-pad stack" (ngSubmit)="resetPassword()">
          <h2>{{ 'app.userForm.resetTitle' | t }}</h2>
          <p class="muted" style="margin: 0">
            {{ 'app.userForm.resetIntro' | t }}
          </p>
          <label class="field">
            <span>{{ 'app.userForm.newPassword' | t }}</span>
            <input
              type="password"
              name="newPassword"
              autocomplete="new-password"
              [(ngModel)]="newPassword"
            />
          </label>
          <div class="row">
            <button class="btn btn-secondary" type="submit" [disabled]="newPassword.length < 8">
              {{ 'app.userForm.setPassword' | t }}
            </button>
            @if (passwordDone()) {
              <span class="status status-ok">{{ 'app.userForm.passwordChanged' | t }}</span>
            }
          </div>
        </form>
      }
    </section>
  `,
  styles: `
    .form {
      max-width: 680px;
    }

    .perms {
      display: grid;
      grid-template-columns: repeat(auto-fill, minmax(240px, 1fr));
      gap: 8px 16px;
    }

    .inactive {
      color: var(--ink-muted);
    }

    code {
      padding: 1px 4px;
      border-radius: 4px;
      background: var(--surface-sunken);
    }
  `,
})
export class UserFormPage {
  readonly id = input<string | undefined>(undefined);

  private readonly users = inject(UsersService);
  private readonly librariesService = inject(LibrariesService);
  private readonly auth = inject(AuthService);
  private readonly router = inject(Router);
  private readonly i18n = inject(I18nService);

  readonly permissions = PERMISSIONS;

  username = '';
  password = '';
  email = '';
  newPassword = '';

  readonly admin = signal(false);
  readonly granted = signal<Set<Permission>>(new Set());
  readonly libraryIds = signal<number[]>([]);
  readonly libraries = signal<Library[]>([]);
  readonly error = signal<ApiError | null>(null);
  readonly busy = signal(false);
  readonly passwordDone = signal(false);

  readonly isNew = computed(() => !this.id());

  constructor() {
    this.librariesService
      .list()
      .pipe(catchError(() => of([] as Library[])))
      .subscribe((libraries) => this.libraries.set(libraries));

    // Inputs are bound after construction, so the load follows the signal
    // rather than reading it once here (see the library form for the same
    // reasoning).
    toObservable(this.id)
      .pipe(
        switchMap((id) => (id ? this.users.get(Number(id)) : EMPTY)),
        takeUntilDestroyed(),
      )
      .subscribe({
        next: (user) => {
          this.username = user.username;
          this.email = user.email ?? '';
          this.admin.set(user.admin);
          this.libraryIds.set(user.libraryIds);
          this.granted.set(
            new Set(
              (Object.entries(user.permissions) as [Permission, boolean][])
                .filter(([, on]) => on)
                .map(([permission]) => permission),
            ),
          );
        },
        error: (error: ApiError) => this.error.set(error),
      });
  }

  isActive(permission: Permission): boolean {
    return ACTIVE_PERMISSIONS.includes(permission);
  }

  label(permission: Permission): string {
    return this.i18n.t(`app.permission.${permission}`);
  }

  has(permission: Permission): boolean {
    return this.granted().has(permission);
  }

  toggle(permission: Permission, on: boolean): void {
    this.granted.update((set) => {
      const next = new Set(set);
      if (on) next.add(permission);
      else next.delete(permission);
      return next;
    });
  }

  toggleLibrary(id: number, on: boolean): void {
    this.libraryIds.update((ids) =>
      on ? [...new Set([...ids, id])] : ids.filter((value) => value !== id),
    );
  }

  valid(): boolean {
    if (!this.isNew()) return true;
    return this.username.trim().length > 0 && this.password.length >= 8;
  }

  save(): void {
    if (this.busy() || !this.valid()) return;
    this.busy.set(true);
    this.error.set(null);

    const permissions = Object.fromEntries(
      PERMISSIONS.map((permission) => [permission, this.granted().has(permission)]),
    ) as Record<Permission, boolean>;

    const email = this.email.trim() || null;
    const id = this.id();

    // Update answers with the user; create answers 204 with no body (§7.1).
    // Neither response is read, so the union is narrowed to what both are.
    const request: Observable<unknown> = id
      ? this.users.update(Number(id), {
          email,
          admin: this.admin(),
          permissions,
          libraryIds: this.libraryIds(),
        })
      : this.users.create({
          username: this.username.trim(),
          password: this.password,
          email,
          admin: this.admin(),
          permissions,
          libraryIds: this.libraryIds(),
        } satisfies CreateUserRequest);

    request.subscribe({
      next: () => {
        this.busy.set(false);
        // Editing yourself can change your own capabilities: reload the
        // session user so the navigation reflects them immediately.
        if (id && Number(id) === this.auth.user()?.id) {
          this.auth.loadCurrentUser().subscribe({ error: () => undefined });
        }
        void this.router.navigate(['/users']);
      },
      error: (error: ApiError) => {
        this.busy.set(false);
        this.error.set(error);
      },
    });
  }

  resetPassword(): void {
    const id = this.id();
    if (!id || this.newPassword.length < 8) return;
    this.passwordDone.set(false);

    this.users
      .changePassword(Number(id), {
        currentPassword: null,
        newPassword: this.newPassword,
      })
      .subscribe({
        next: () => {
          this.newPassword = '';
          this.passwordDone.set(true);
        },
        error: (error: ApiError) => this.error.set(error),
      });
  }
}
