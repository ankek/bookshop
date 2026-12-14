import {
  ChangeDetectionStrategy,
  ChangeDetectorRef,
  Component,
  DestroyRef,
  ElementRef,
  HostListener,
  computed,
  effect,
  inject,
  signal,
  viewChild,
} from '@angular/core';
import { takeUntilDestroyed, toSignal } from '@angular/core/rxjs-interop';
import {
  ActivatedRoute,
  NavigationEnd,
  Router,
  RouterLink,
  RouterLinkActive,
  RouterOutlet,
} from '@angular/router';
import { of } from 'rxjs';
import { catchError, filter, map } from 'rxjs/operators';

import { I18nService } from '../../core/i18n/i18n.service';
import { TranslatePipe } from '../../core/i18n/translate.pipe';
import { AuthService } from '../../core/auth/auth.service';
import { LibrariesService } from '../../core/services/libraries.service';
import { TasksService } from '../../core/services/tasks.service';
import { Task } from '../../core/api/types';

/** How often the header checks whether a scan is running. */
const HEARTBEAT_MS = 4000;

/** Below this width the sidebar becomes an off-canvas drawer (keep in sync with the media query). */
const DRAWER_BREAKPOINT_PX = 900;

const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled])';

@Component({
  selector: 'app-shell',
  changeDetection: ChangeDetectionStrategy.OnPush,
  imports: [RouterOutlet, RouterLink, RouterLinkActive, TranslatePipe],
  template: `
    <header class="mobilebar">
      <a class="brand" routerLink="/books">
        <span class="mark" aria-hidden="true">B</span>
        <!-- Not .brand-name: the rail's brand stays the single canonical one. -->
        <span class="mobilebar-name">{{ appName() }}</span>
      </a>
      <button
        #menuButton
        type="button"
        class="menu-btn"
        aria-controls="app-rail"
        [attr.aria-expanded]="menuOpen()"
        (click)="menuOpen() ? closeMenu() : openMenu()"
      >
        {{ 'app.shell.menu.open' | t }}
      </button>
    </header>
    <div class="scrim" [class.open]="menuOpen()" aria-hidden="true" (click)="closeMenu()"></div>

    <div class="layout">
      <nav
        #rail
        id="app-rail"
        class="rail"
        [class.open]="menuOpen()"
        [attr.aria-label]="'app.shell.nav.main' | t"
        (click)="onRailClick($event)"
        (keydown)="onRailKeydown($event)"
      >
        <div class="rail-head">
          <a class="brand" routerLink="/books">
            <span class="mark" aria-hidden="true">B</span>
            <span class="brand-name">{{ appName() }}</span>
          </a>
          <button
            #closeButton
            type="button"
            class="close-btn"
            [attr.aria-label]="'app.shell.menu.close' | t"
            (click)="closeMenu()"
          >
            <span aria-hidden="true">&times;</span>
          </button>
        </div>

        <div class="group">
          <span class="group-label">{{ 'app.shell.nav.browse' | t }}</span>
          <a routerLink="/books" routerLinkActive="active" class="link">{{
            'app.shell.nav.allBooks' | t
          }}</a>
          <a routerLink="/authors" routerLinkActive="active" class="link">{{
            'app.shell.nav.authors' | t
          }}</a>
          <a routerLink="/series" routerLinkActive="active" class="link">{{
            'app.shell.nav.series' | t
          }}</a>
        </div>

        @if (libraries().length) {
          <div class="group">
            <span class="group-label">{{ 'app.shell.nav.libraries' | t }}</span>
            @for (library of libraries(); track library.id) {
              <a
                class="link"
                [routerLink]="['/books']"
                [queryParams]="{ libraryId: library.id }"
                routerLinkActive="active"
                [routerLinkActiveOptions]="{
                  queryParams: 'exact',
                  paths: 'exact',
                  matrixParams: 'ignored',
                  fragment: 'ignored',
                }"
              >
                <span class="truncate">{{ library.name }}</span>
                <span class="count">{{ library.bookCount }}</span>
              </a>
            }
          </div>
        }

        @if (showAdmin()) {
          <div class="group">
            <span class="group-label">{{ 'app.shell.nav.administration' | t }}</span>
            @if (canManageLibrary()) {
              <a routerLink="/libraries" routerLinkActive="active" class="link">{{
                'app.shell.nav.libraries' | t
              }}</a>
            }
            @if (canManageLibrary() && libraries().length) {
              <a
                [routerLink]="['/libraries', libraries()[0].id, 'duplicates']"
                routerLinkActive="active"
                class="link"
                >{{ 'duplicates.nav' | t }}</a
              >
            }
            @if (isAdmin()) {
              <a routerLink="/users" routerLinkActive="active" class="link">{{
                'app.shell.nav.users' | t
              }}</a>
              <a routerLink="/settings" routerLinkActive="active" class="link">{{
                'app.shell.nav.settings' | t
              }}</a>
              <a routerLink="/logs" routerLinkActive="active" class="link">{{ 'logs.nav' | t }}</a>
              <a routerLink="/audit" routerLinkActive="active" class="link">{{
                'audit.nav' | t
              }}</a>
            }
            @if (canReviewMetadata()) {
              <a routerLink="/metadata/review" routerLinkActive="active" class="link">{{
                'metadata.review.nav' | t
              }}</a>
            }
            <a routerLink="/tasks" routerLinkActive="active" class="link">{{
              'app.shell.nav.tasks' | t
            }}</a>
          </div>
        }

        <div class="rail-footer">
          <a routerLink="/account" routerLinkActive="active" class="link account">
            <span class="avatar" aria-hidden="true">{{ initial() }}</span>
            <span class="stack" style="gap: 0">
              <span class="truncate">{{ user()?.username }}</span>
              <span class="role">{{ (isAdmin() ? 'app.role.admin' : 'app.role.reader') | t }}</span>
            </span>
          </a>
          <button type="button" class="link signout" (click)="signOut()">
            {{ 'app.shell.signOut' | t }}
          </button>
        </div>
      </nav>

      <div class="main">
        <header class="topbar">
          <form class="search" role="search" (submit)="submitSearch($event)">
            <input
              type="search"
              name="q"
              [placeholder]="'app.shell.search.placeholder' | t"
              [attr.aria-label]="'app.shell.search.label' | t"
              [value]="query()"
              (input)="query.set($any($event.target).value)"
            />
          </form>

          @if (runningTask(); as task) {
            <a class="scan-pill" routerLink="/tasks">
              <span class="spinner" aria-hidden="true"></span>
              <span>{{ label(task) }}</span>
            </a>
          }
        </header>

        <main class="content">
          <router-outlet />
        </main>
      </div>
    </div>
  `,
  styles: `
    .layout {
      display: grid;
      grid-template-columns: var(--rail-width) 1fr;
      height: 100vh;
    }

    .rail {
      display: flex;
      overflow-y: auto;
      flex-direction: column;
      gap: 22px;
      padding: 18px 12px;
      border-right: 1px solid var(--rail-border);
      background: var(--rail);
      color: var(--rail-ink);
    }

    .rail-head {
      display: flex;
      gap: 8px;
      align-items: center;
      justify-content: space-between;
    }

    .mobilebar,
    .scrim,
    .close-btn {
      display: none;
    }

    .brand {
      display: flex;
      gap: 10px;
      align-items: center;
      padding: 4px 8px 0;
      font-size: 15px;
      font-weight: 600;
    }

    .mark {
      display: grid;
      width: 26px;
      height: 26px;
      border-radius: 6px;
      background: var(--accent);
      color: #fff;
      font-family: var(--font-serif);
      font-size: 15px;
      place-items: center;
    }

    .group {
      display: flex;
      flex-direction: column;
      gap: 2px;
    }

    .group-label {
      padding: 0 8px 6px;
      font-size: 11px;
      font-weight: 600;
      letter-spacing: 0.06em;
      text-transform: uppercase;
      color: var(--rail-ink-muted);
    }

    .link {
      display: flex;
      gap: 8px;
      align-items: center;
      justify-content: space-between;
      padding: 7px 8px;
      border: none;
      border-radius: var(--radius);
      background: none;
      color: var(--rail-ink-muted);
      font: inherit;
      text-align: left;
      cursor: pointer;
      transition:
        background 0.12s ease,
        color 0.12s ease;
    }

    .link:hover {
      background: var(--rail-raised);
      color: var(--rail-ink);
    }

    .link.active {
      background: var(--rail-raised);
      color: var(--rail-ink);
      box-shadow: inset 2px 0 0 var(--accent);
    }

    .count {
      font-size: 11px;
      font-variant-numeric: tabular-nums;
      color: var(--rail-ink-muted);
    }

    .rail-footer {
      display: flex;
      flex-direction: column;
      gap: 2px;
      margin-top: auto;
      padding-top: 12px;
      border-top: 1px solid var(--rail-border);
    }

    .account {
      justify-content: flex-start;
    }

    .avatar {
      display: grid;
      flex: none;
      width: 26px;
      height: 26px;
      border-radius: 50%;
      background: var(--rail-raised);
      color: var(--rail-ink);
      font-size: 12px;
      font-weight: 600;
      place-items: center;
    }

    .role {
      font-size: 11px;
      color: var(--rail-ink-muted);
    }

    .main {
      display: flex;
      overflow: hidden;
      flex-direction: column;
    }

    .topbar {
      display: flex;
      z-index: 1;
      gap: 14px;
      align-items: center;
      padding: 12px 24px;
      border-bottom: 1px solid var(--border);
      background: var(--surface);
    }

    .search {
      flex: 1;
      max-width: 520px;
    }

    .scan-pill {
      display: flex;
      gap: 8px;
      align-items: center;
      padding: 5px 12px;
      border-radius: 999px;
      background: var(--warning-soft);
      color: var(--warning);
      font-size: 12px;
      font-weight: 550;
    }

    .spinner {
      width: 10px;
      height: 10px;
      border: 2px solid currentcolor;
      border-radius: 50%;
      border-right-color: transparent;
      animation: spin 0.9s linear infinite;
    }

    @keyframes spin {
      to {
        transform: rotate(360deg);
      }
    }

    .content {
      overflow-y: auto;
      flex: 1;
      padding: 24px;
    }

    @media (width < 900px) {
      .mobilebar {
        position: sticky;
        z-index: 20;
        top: 0;
        display: flex;
        gap: 12px;
        align-items: center;
        justify-content: space-between;
        padding: 8px 16px;
        background: var(--rail);
        color: var(--rail-ink);
      }

      .menu-btn,
      .close-btn {
        min-height: 40px;
        padding: 0 14px;
        border: 1px solid var(--rail-border);
        border-radius: var(--radius);
        background: var(--rail-raised);
        color: var(--rail-ink);
        font: inherit;
        cursor: pointer;
      }

      .close-btn {
        display: grid;
        width: 40px;
        padding: 0;
        font-size: 22px;
        line-height: 1;
        place-items: center;
      }

      .menu-btn:focus-visible,
      .close-btn:focus-visible {
        outline: 2px solid var(--rail-ink);
        outline-offset: 2px;
      }

      .layout {
        grid-template-columns: minmax(0, 1fr);
        height: auto;
      }

      .rail {
        position: fixed;
        z-index: 40;
        inset: 0 auto 0 0;
        width: min(300px, 85vw);
        transform: translateX(-100%);
        visibility: hidden;
        transition:
          transform 0.2s ease,
          visibility 0s linear 0.2s;
        overscroll-behavior: contain;
      }

      .rail.open {
        transform: none;
        visibility: visible;
        transition:
          transform 0.2s ease,
          visibility 0s;
      }

      .scrim {
        position: fixed;
        z-index: 30;
        inset: 0;
        background: rgb(0 0 0 / 55%);
      }

      .scrim.open {
        display: block;
      }

      .link {
        min-height: 40px;
      }

      .main {
        overflow: visible;
        min-width: 0;
      }

      .topbar {
        flex-wrap: wrap;
        padding: 12px 16px;
      }

      .search {
        flex: 1 1 200px;
        min-width: 0;
        max-width: none;
      }

      .content {
        padding: 16px;
      }
    }

    @media (prefers-reduced-motion: reduce) {
      .rail,
      .rail.open {
        transition: none;
      }
    }
  `,
})
export class Shell {
  private readonly auth = inject(AuthService);
  private readonly librariesService = inject(LibrariesService);
  private readonly tasks = inject(TasksService);
  private readonly router = inject(Router);
  private readonly route = inject(ActivatedRoute);
  private readonly i18n = inject(I18nService);

  readonly user = this.auth.user;
  readonly isAdmin = this.auth.isAdmin;
  readonly query = signal('');
  readonly menuOpen = signal(false);

  private readonly cdr = inject(ChangeDetectorRef);
  private readonly destroyRef = inject(DestroyRef);
  private readonly rail = viewChild<ElementRef<HTMLElement>>('rail');
  private readonly menuButton = viewChild<ElementRef<HTMLButtonElement>>('menuButton');
  private readonly closeButton = viewChild<ElementRef<HTMLButtonElement>>('closeButton');

  readonly appName = computed(() => this.auth.settings()?.appName ?? 'BookShop');
  readonly canManageLibrary = computed(() => this.auth.can('CAN_MANAGE_LIBRARY'));
  readonly canReviewMetadata = computed(() => this.auth.can('CAN_BULK_METADATA_REFRESH'));
  readonly showAdmin = computed(
    () => this.isAdmin() || this.canManageLibrary() || this.canReviewMetadata(),
  );
  readonly initial = computed(() => this.user()?.username?.[0]?.toUpperCase() ?? '?');

  private readonly librarySignal = toSignal(
    this.librariesService.list().pipe(catchError(() => of([]))),
    { initialValue: [] },
  );
  readonly libraries = computed(() => this.librarySignal());

  /**
   * The header's scan indicator. Fed by push while connected; the slow poll
   * (A24 fallback) runs only while the socket is down and stops as soon as
   * nothing is running.
   */
  readonly runningTask = toSignal(
    this.tasks.watchList(5, HEARTBEAT_MS).pipe(
      map((page) => page?.content.find((task) => task.status === 'RUNNING') ?? null),
      takeUntilDestroyed(),
    ),
    { initialValue: null },
  );

  private syncQuery(): void {
    this.route.queryParams.pipe(takeUntilDestroyed()).subscribe((params) => {
      this.query.set((params['search'] as string) ?? '');
    });
  }

  constructor() {
    this.syncQuery();

    // Lock page scroll while the drawer is open.
    effect(() => {
      document.body.style.overflow = this.menuOpen() ? 'hidden' : '';
    });
    this.destroyRef.onDestroy(() => (document.body.style.overflow = ''));

    this.router.events
      .pipe(
        filter((event) => event instanceof NavigationEnd),
        takeUntilDestroyed(),
      )
      .subscribe(() => this.closeMenu());
  }

  openMenu(): void {
    this.menuOpen.set(true);
    // Render first so the drawer is visible, then move focus into it.
    this.cdr.detectChanges();
    this.closeButton()?.nativeElement.focus();
  }

  closeMenu(): void {
    if (!this.menuOpen()) return;
    this.menuOpen.set(false);
    this.cdr.detectChanges();
    this.menuButton()?.nativeElement.focus();
  }

  @HostListener('document:keydown.escape')
  onEscape(): void {
    this.closeMenu();
  }

  @HostListener('window:resize')
  onResize(): void {
    if (window.innerWidth >= DRAWER_BREAKPOINT_PX && this.menuOpen()) {
      this.menuOpen.set(false);
    }
  }

  onRailClick(event: Event): void {
    const target = event.target as HTMLElement;
    if (this.menuOpen() && target.closest('a[href], .signout')) this.closeMenu();
  }

  /** Keeps Tab inside the open drawer. */
  onRailKeydown(event: KeyboardEvent): void {
    if (event.key !== 'Tab' || !this.menuOpen()) return;
    const items = Array.from(
      this.rail()?.nativeElement.querySelectorAll<HTMLElement>(FOCUSABLE) ?? [],
    );
    if (!items.length) return;
    const first = items[0];
    const last = items[items.length - 1];
    const active = document.activeElement;
    if (event.shiftKey && active === first) {
      event.preventDefault();
      last.focus();
    } else if (!event.shiftKey && active === last) {
      event.preventDefault();
      first.focus();
    }
  }

  label(task: Task): string {
    const { processed, total } = task.progress;
    if (total > 0) {
      return this.i18n.t('app.shell.scan.percent', {
        percent: Math.round((processed / total) * 100),
      });
    }
    return this.i18n.t('app.shell.scan.running');
  }

  submitSearch(event: Event): void {
    event.preventDefault();
    const q = this.query().trim();
    void this.router.navigate(['/books'], {
      queryParams: { search: q || null },
      queryParamsHandling: 'merge',
    });
  }

  signOut(): void {
    this.auth.logout().subscribe(() => void this.router.navigate(['/login']));
  }
}
