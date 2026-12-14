import { provideHttpClient } from '@angular/common/http';
import { provideHttpClientTesting } from '@angular/common/http/testing';
import { TestBed } from '@angular/core/testing';
import { provideRouter } from '@angular/router';
import { of } from 'rxjs';
import { beforeEach, describe, expect, it } from 'vitest';

import { Book } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { BooksService } from '../../core/services/books.service';
import { BookDetailPage } from './book-detail.page';

const BOOK = {
  id: 7,
  libraryId: 1,
  metadata: { title: 'Dune', authors: [], categories: [], tags: [] },
  files: [],
  deleted: false,
  addedAt: '2026-09-14T21:42:00Z',
  readStatus: 'UNREAD',
  hiddenCopyCount: 0,
} as unknown as Book;

async function render(permissions: string[] = ['CAN_EDIT_METADATA', 'CAN_DELETE_BOOK']) {
  TestBed.resetTestingModule();
  TestBed.configureTestingModule({
    providers: [
      provideHttpClient(),
      provideHttpClientTesting(),
      provideRouter([]),
      { provide: BooksService, useValue: { get: () => of(BOOK), remove: () => of(undefined) } },
      { provide: AuthService, useValue: { can: (p: string) => permissions.includes(p) } },
    ],
  });
  const fixture = TestBed.createComponent(BookDetailPage);
  document.body.appendChild(fixture.nativeElement);
  fixture.componentRef.setInput('id', '7');
  await fixture.whenStable();
  fixture.detectChanges();
  const el = fixture.nativeElement as HTMLElement;
  const q = (id: string) => el.querySelector<HTMLElement>(`[data-testid="${id}"]`);
  const settle = async () => {
    fixture.detectChanges();
    await fixture.whenStable();
    fixture.detectChanges();
  };
  const key = async (target: Element | null, k: string) => {
    target?.dispatchEvent(
      new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true }),
    );
    await settle();
  };
  const labels = () =>
    Array.from(el.querySelectorAll('[role="menuitem"]')).map((i) => i.textContent?.trim());
  return { fixture, el, q, settle, key, labels };
}

describe('BookDetailPage Manage menu', () => {
  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('is a collapsed menu button until opened by click', async () => {
    const t = await render();
    const button = t.q('manage-trigger')!;
    expect(button.getAttribute('aria-haspopup')).toBe('menu');
    expect(button.getAttribute('aria-expanded')).toBe('false');
    expect(t.el.querySelector('[role="menu"]')).toBeNull();

    button.click();
    await t.settle();
    expect(button.getAttribute('aria-expanded')).toBe('true');
    expect(button.getAttribute('aria-controls')).toBe(t.el.querySelector('[role="menu"]')?.id);
    expect(t.labels()).toEqual(['Edit', 'Change cover', 'Fetch metadata', 'Delete book']);
    expect(t.el.querySelector('[role="separator"]')).not.toBeNull();
    expect(t.q('delete-open')?.classList.contains('danger')).toBe(true);
  });

  it('Enter opens and focuses the first item; arrows, Home and End move', async () => {
    const t = await render();
    const button = t.q('manage-trigger')!;
    button.focus();
    await t.key(button, 'Enter');
    expect(document.activeElement).toBe(t.q('edit-metadata'));
    await t.key(document.activeElement, 'ArrowDown');
    expect(document.activeElement).toBe(t.q('cover-open'));
    await t.key(document.activeElement, 'End');
    expect(document.activeElement).toBe(t.q('delete-open'));
    await t.key(document.activeElement, 'ArrowDown');
    expect(document.activeElement).toBe(t.q('edit-metadata'));
    await t.key(document.activeElement, 'ArrowUp');
    expect(document.activeElement).toBe(t.q('delete-open'));
    await t.key(document.activeElement, 'Home');
    expect(document.activeElement).toBe(t.q('edit-metadata'));
  });

  it('ArrowUp on the button opens at the last item', async () => {
    const t = await render();
    await t.key(t.q('manage-trigger'), 'ArrowUp');
    expect(document.activeElement).toBe(t.q('delete-open'));
  });

  it('Escape closes and returns focus to the button; Tab closes', async () => {
    const t = await render();
    const button = t.q('manage-trigger')!;
    await t.key(button, 'ArrowDown');
    await t.key(document.activeElement, 'Escape');
    expect(t.el.querySelector('[role="menu"]')).toBeNull();
    expect(document.activeElement).toBe(button);

    await t.key(button, 'ArrowDown');
    await t.key(document.activeElement, 'Tab');
    expect(t.el.querySelector('[role="menu"]')).toBeNull();
  });

  it('closes on a click outside', async () => {
    const t = await render();
    t.q('manage-trigger')!.click();
    await t.settle();
    document.body.click();
    await t.settle();
    expect(t.el.querySelector('[role="menu"]')).toBeNull();
  });

  it('Edit closes the menu and starts editing', async () => {
    const t = await render();
    t.q('manage-trigger')!.click();
    await t.settle();
    t.q('edit-metadata')!.click();
    expect(t.fixture.componentInstance.editing()).toBe(true);
    expect(t.fixture.componentInstance.menuOpen()).toBe(false);
  });

  it('Delete closes the menu and opens the confirm dialog', async () => {
    const t = await render();
    t.q('manage-trigger')!.click();
    await t.settle();
    t.q('delete-open')!.click();
    await t.settle();
    expect(t.el.querySelector('[role="menu"]')).toBeNull();
    expect(t.el.querySelector('[role="dialog"]')).not.toBeNull();
  });

  it('Change cover and Fetch metadata open their dialogs; focus lands back on Manage', async () => {
    const t = await render();
    const button = t.q('manage-trigger')!;
    button.click();
    await t.settle();
    t.q('cover-open')!.click();
    await t.settle();
    expect(t.q('cover-dialog')).not.toBeNull();
    t.q('cover-dialog')!.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }),
    );
    await t.settle();
    expect(t.q('cover-dialog')).toBeNull();
    expect(document.activeElement).toBe(button);

    button.click();
    await t.settle();
    t.q('fetch-open')!.click();
    await t.settle();
    expect(t.el.querySelector('[role="dialog"]')).not.toBeNull();
  });

  it('shows only the permitted items, and no button without any', async () => {
    const del = await render(['CAN_DELETE_BOOK']);
    del.q('manage-trigger')!.click();
    await del.settle();
    expect(del.labels()).toEqual(['Delete book']);
    expect(del.el.querySelector('[role="separator"]')).toBeNull();

    const edit = await render(['CAN_EDIT_METADATA']);
    edit.q('manage-trigger')!.click();
    await edit.settle();
    expect(edit.labels()).toEqual(['Edit', 'Change cover', 'Fetch metadata']);

    const none = await render([]);
    expect(none.q('manage-trigger')).toBeNull();
  });
});
