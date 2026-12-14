import { Routes } from '@angular/router';

import {
  adminGuard,
  authGuard,
  permissionGuard,
  setupGuard,
  setupPageGuard,
} from './core/auth/auth.guard';

/**
 * Route table.
 *
 * `setupGuard` runs before the authenticated shell so a fresh installation
 * lands on the setup screen instead of a login form no account can satisfy.
 * The permission guards mirror the server's middleware: they hide a screen the
 * API would refuse anyway, rather than being the check that matters.
 */
export const routes: Routes = [
  {
    path: 'setup',
    canActivate: [setupPageGuard],
    loadComponent: () => import('./features/setup/setup.page').then((m) => m.SetupPage),
  },
  {
    path: 'login',
    canActivate: [setupGuard],
    loadComponent: () => import('./features/login/login.page').then((m) => m.LoginPage),
  },
  {
    path: '',
    canActivate: [setupGuard, authGuard],
    loadComponent: () => import('./features/shell/shell').then((m) => m.Shell),
    children: [
      { path: '', pathMatch: 'full', redirectTo: 'books' },
      {
        path: 'books',
        loadComponent: () => import('./features/books/book-list.page').then((m) => m.BookListPage),
      },
      {
        path: 'books/:id',
        loadComponent: () =>
          import('./features/books/book-detail.page').then((m) => m.BookDetailPage),
      },
      {
        path: 'authors',
        data: { kind: 'authors' },
        loadComponent: () => import('./features/books/catalog.page').then((m) => m.CatalogPage),
      },
      {
        path: 'series',
        data: { kind: 'series' },
        loadComponent: () => import('./features/books/catalog.page').then((m) => m.CatalogPage),
      },
      {
        path: 'libraries',
        canActivate: [permissionGuard('CAN_MANAGE_LIBRARY')],
        loadComponent: () =>
          import('./features/libraries/library-list.page').then((m) => m.LibraryListPage),
      },
      {
        path: 'libraries/new',
        canActivate: [permissionGuard('CAN_MANAGE_LIBRARY')],
        loadComponent: () =>
          import('./features/libraries/library-form.page').then((m) => m.LibraryFormPage),
      },
      {
        path: 'libraries/:id/duplicates',
        canActivate: [permissionGuard('CAN_MANAGE_LIBRARY')],
        loadComponent: () =>
          import('./features/duplicates/duplicates.page').then((m) => m.DuplicatesPage),
      },
      {
        path: 'libraries/:id',
        canActivate: [permissionGuard('CAN_MANAGE_LIBRARY')],
        loadComponent: () =>
          import('./features/libraries/library-form.page').then((m) => m.LibraryFormPage),
      },
      {
        path: 'users',
        canActivate: [adminGuard],
        loadComponent: () => import('./features/users/user-list.page').then((m) => m.UserListPage),
      },
      {
        path: 'users/new',
        canActivate: [adminGuard],
        loadComponent: () => import('./features/users/user-form.page').then((m) => m.UserFormPage),
      },
      {
        path: 'users/:id',
        canActivate: [adminGuard],
        loadComponent: () => import('./features/users/user-form.page').then((m) => m.UserFormPage),
      },
      {
        path: 'settings',
        canActivate: [adminGuard],
        loadComponent: () =>
          import('./features/settings/settings.page').then((m) => m.SettingsPage),
      },
      {
        path: 'logs',
        canActivate: [adminGuard],
        loadComponent: () => import('./features/logs/log.page').then((m) => m.LogPage),
      },
      {
        path: 'audit',
        canActivate: [adminGuard],
        loadComponent: () =>
          import('./features/audit/audit-list.page').then((m) => m.AuditListPage),
      },
      {
        path: 'metadata/review',
        canActivate: [permissionGuard('CAN_BULK_METADATA_REFRESH')],
        loadComponent: () => import('./features/metadata/review.page').then((m) => m.ReviewPage),
      },
      {
        path: 'tasks',
        loadComponent: () => import('./features/tasks/task-list.page').then((m) => m.TaskListPage),
      },
      {
        path: 'account',
        loadComponent: () => import('./features/account/account.page').then((m) => m.AccountPage),
      },
    ],
  },
  { path: '**', redirectTo: '' },
];
