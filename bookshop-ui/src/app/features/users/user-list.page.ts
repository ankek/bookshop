import { ChangeDetectionStrategy, Component, inject, signal } from '@angular/core';
import { RouterLink } from '@angular/router';
import { forkJoin, of } from 'rxjs';
import { catchError, map } from 'rxjs/operators';

import { ApiError } from '../../core/api/api';
import { Library, PERMISSIONS, User } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { UsersService } from '../../core/services/users.service';
import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { ErrorBanner } from '../../shared/components/error-banner';

@Component({
  selector: 'app-user-list-page',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterLink, ErrorBanner, TranslatePipe],
  template: `
    <section class="stack">
      <header class="spread">
        <div class="stack" style="gap: 2px">
          <h1>{{ 'app.users.title' | t }}</h1>
          <span class="muted">{{ 'app.users.subtitle' | t }}</span>
        </div>
        <a class="btn btn-primary" routerLink="/users/new">{{ 'app.users.add' | t }}</a>
      </header>

      <app-error-banner [error]="error()" />

      @if (users(); as list) {
        <div class="card">
          <table class="table">
            <thead>
              <tr>
                <th>{{ 'app.users.col.user' | t }}</th>
                <th>{{ 'app.users.col.capabilities' | t }}</th>
                <th>{{ 'app.users.col.libraries' | t }}</th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              @for (user of list; track user.id) {
                <tr>
                  <td>
                    <span class="stack" style="gap: 2px">
                      <a class="name" [routerLink]="['/users', user.id]">{{ user.username }}</a>
                      <span class="faint">{{ user.email ?? ('app.users.noEmail' | t) }}</span>
                    </span>
                  </td>
                  <td>
                    @if (user.admin) {
                      <span class="chip chip-accent">{{ 'app.users.adminAll' | t }}</span>
                    } @else {
                      <span class="muted">{{
                        'app.users.granted' | t: { granted: granted(user), total: total }
                      }}</span>
                    }
                  </td>
                  <td class="muted">{{ libraryNames(user) }}</td>
                  <td style="text-align: right">
                    <div class="row" style="justify-content: flex-end">
                      <a class="btn btn-secondary btn-sm" [routerLink]="['/users', user.id]">{{
                        'app.users.edit' | t
                      }}</a>
                      @if (user.id !== currentUserId()) {
                        <button class="btn btn-ghost btn-sm" (click)="remove(user)">
                          {{ 'app.users.delete' | t }}
                        </button>
                      }
                    </div>
                  </td>
                </tr>
              }
            </tbody>
          </table>
        </div>
      } @else if (!error()) {
        <p class="muted">{{ 'app.users.loading' | t }}</p>
      }
    </section>
  `,
  styles: `
    .name {
      font-weight: 550;
    }

    .name:hover {
      color: var(--accent);
    }
  `,
})
export class UserListPage {
  private readonly users_ = inject(UsersService);
  private readonly libraries = inject(LibrariesService);
  private readonly auth = inject(AuthService);
  private readonly i18n = inject(I18nService);

  readonly total = PERMISSIONS.length;
  readonly users = signal<User[] | null>(null);
  readonly error = signal<ApiError | null>(null);

  private readonly libraryIndex = signal<Map<number, Library>>(new Map());

  constructor() {
    this.load();
  }

  currentUserId(): number | undefined {
    return this.auth.user()?.id;
  }

  granted(user: User): number {
    return Object.values(user.permissions).filter(Boolean).length;
  }

  libraryNames(user: User): string {
    if (user.admin) return this.i18n.t('app.users.allLibraries');
    if (user.libraryIds.length === 0) return this.i18n.t('app.users.noneAssigned');
    const index = this.libraryIndex();
    return user.libraryIds.map((id) => index.get(id)?.name ?? `#${id}`).join(', ');
  }

  remove(user: User): void {
    // The server refuses to delete the last administrator; that refusal is
    // surfaced rather than pre-empted, so one rule lives in one place.
    if (!confirm(this.i18n.t('app.users.confirmDelete', { username: user.username }))) return;
    this.users_.remove(user.id).subscribe({
      next: () => this.load(),
      error: (error: ApiError) => this.error.set(error),
    });
  }

  private load(): void {
    forkJoin({
      users: this.users_.list(),
      libraries: this.libraries.list().pipe(catchError(() => of([] as Library[]))),
    })
      .pipe(
        map(({ users, libraries }) => {
          this.libraryIndex.set(new Map(libraries.map((library) => [library.id, library])));
          return users.content;
        }),
      )
      .subscribe({
        next: (users) => this.users.set(users),
        error: (error: ApiError) => this.error.set(error),
      });
  }
}
