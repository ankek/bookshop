import { Component, viewChild } from '@angular/core';
import { TestBed } from '@angular/core/testing';
import { of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../../core/api/api';
import { ApiErrorCode } from '../../core/api/types';
import { AuthService } from '../../core/auth/auth.service';
import { MetadataService, toMetadataError } from '../../core/services/metadata.service';
import { BulkEditDialog } from './bulk-edit-dialog.component';

@Component({
  selector: 'app-host',
  imports: [BulkEditDialog],
  template: `
    <button type="button" data-testid="trigger" (click)="dialog().open()">Bulk edit</button>
    <app-bulk-edit-dialog [bookIds]="ids" (saved)="saved = $event" (closed)="closed = true" />
  `,
})
class Host {
  ids: number[] = [1, 2, 3];
  saved: number | null = null;
  closed = false;
  readonly dialog = viewChild.required(BulkEditDialog);
}

describe('BulkEditDialog', () => {
  const bulkEdit = vi.fn();
  let allowed = true;

  async function setup(ids: number[] = [1, 2, 3]) {
    TestBed.resetTestingModule();
    bulkEdit.mockReset().mockReturnValue(of({ updated: 3 }));
    TestBed.configureTestingModule({
      providers: [
        { provide: AuthService, useValue: { can: () => allowed } },
        { provide: MetadataService, useValue: { bulkEdit } },
      ],
    });
    const fixture = TestBed.createComponent(Host);
    fixture.componentInstance.ids = ids;
    document.body.appendChild(fixture.nativeElement);
    fixture.detectChanges();
    const el = fixture.nativeElement as HTMLElement;
    const q = <T extends HTMLElement>(id: string) =>
      el.querySelector<T>(`[data-testid="${id}"]`) as T;
    const settle = async () => {
      fixture.detectChanges();
      await fixture.whenStable();
      fixture.detectChanges();
    };
    const type = async (id: string, value: string) => {
      const input = q<HTMLInputElement>(id);
      input.value = value;
      input.dispatchEvent(new Event('input', { bubbles: true }));
      await settle();
    };
    const chip = async (id: string, value: string) => {
      await type(id, value);
      q(id).dispatchEvent(
        new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }),
      );
      await settle();
    };
    const key = async (target: HTMLElement, k: string, shiftKey = false) => {
      target.dispatchEvent(
        new KeyboardEvent('keydown', { key: k, shiftKey, bubbles: true, cancelable: true }),
      );
      await settle();
    };
    const trigger = q<HTMLButtonElement>('trigger');
    trigger.focus();
    trigger.click();
    await settle();
    return { fixture, host: fixture.componentInstance, el, q, settle, type, chip, key, trigger };
  }

  beforeEach(() => {
    allowed = true;
    document.body.innerHTML = '';
  });

  it('renders nothing without CAN_BULK_EDIT', async () => {
    allowed = false;
    const t = await setup();
    expect(t.el.querySelector('[data-testid="bulk-dialog"]')).toBeNull();
  });

  it('is a labelled modal headed "Edit N books" and focuses inside', async () => {
    const t = await setup();
    const dialog = t.q('bulk-dialog');
    expect(dialog.getAttribute('role')).toBe('dialog');
    expect(dialog.getAttribute('aria-modal')).toBe('true');
    expect(t.q('bulk-title').textContent).toContain('Edit 3 books');
    expect(dialog.contains(document.activeElement)).toBe(true);
  });

  it('asks for a change before reviewing', async () => {
    const t = await setup();
    t.q('bulk-review').click();
    await t.settle();
    expect(t.q('bulk-nothing')).toBeTruthy();
    expect(bulkEdit).not.toHaveBeenCalled();
  });

  it('sends set, add, remove and lock changes after a count confirmation', async () => {
    const t = await setup();
    await t.type('bulk-value-publisher', 'Tor');
    await t.chip('bulk-add-tags', 'sci-fi');
    await t.chip('bulk-remove-categories', 'Misc');
    const lock = t.q<HTMLSelectElement>('bulk-lock-title');
    lock.value = 'lock';
    lock.dispatchEvent(new Event('change', { bubbles: true }));
    await t.settle();
    t.q('bulk-review').click();
    await t.settle();
    expect(t.q('bulk-confirm-count').textContent).toContain('3 books');
    expect(t.q('bulk-confirm').textContent).toContain('Edit 3 books');
    expect(bulkEdit).not.toHaveBeenCalled();
    t.q('bulk-confirm').click();
    await t.settle();
    expect(bulkEdit).toHaveBeenCalledWith({
      bookIds: [1, 2, 3],
      set: { publisher: 'Tor' },
      add: { tags: ['sci-fi'] },
      remove: { categories: ['Misc'] },
      locks: { titleLocked: true },
    });
    expect(t.host.saved).toBe(3);
    expect(t.el.querySelector('[data-testid="bulk-dialog"]')).toBeNull();
  });

  it('an applied empty value clears the field (null); unticked fields are omitted', async () => {
    const t = await setup();
    t.q<HTMLInputElement>('bulk-apply-publisher').click();
    await t.settle();
    t.q('bulk-review').click();
    await t.settle();
    t.q('bulk-confirm').click();
    await t.settle();
    expect(bulkEdit).toHaveBeenCalledWith({ bookIds: [1, 2, 3], set: { publisher: null } });
  });

  it('blocks the same value in Add and Remove (case-insensitive)', async () => {
    const t = await setup();
    await t.chip('bulk-add-authors', 'Frank Herbert');
    await t.chip('bulk-remove-authors', 'frank herbert');
    expect(t.q('bulk-conflict').textContent).toContain('Frank Herbert');
    expect(t.q<HTMLButtonElement>('bulk-review').disabled).toBe(true);
  });

  it('removes a chip with its button, named by sr-only text', async () => {
    const t = await setup();
    await t.chip('bulk-add-tags', 'x');
    const remove = t.q<HTMLButtonElement>('bulk-add-tags-remove-x');
    expect(remove.textContent).toContain('Remove x');
    expect(remove.hasAttribute('aria-label')).toBe(false);
    remove.click();
    await t.settle();
    expect(t.el.querySelector('[data-testid="bulk-add-tags-remove-x"]')).toBeNull();
  });

  it('shows the limit message and blocks over 500 books', async () => {
    const t = await setup(Array.from({ length: 501 }, (_, i) => i + 1));
    expect(t.q('bulk-limit').textContent).toContain('At most 500 books');
    expect(t.q<HTMLButtonElement>('bulk-review').disabled).toBe(true);
  });

  it.each([
    ['BULK_LIMIT_EXCEEDED', 400, 'At most 500 books can be edited per request'],
    ['BOOK_NOT_FOUND', 404, 'no longer exist'],
    ['SOMETHING_ELSE', 500, 'The bulk edit failed'],
  ])('maps %s to a message and returns to the form', async (code, status, text) => {
    const t = await setup();
    bulkEdit.mockReturnValue(
      throwError(() => toMetadataError(new ApiError(code as ApiErrorCode, 'x', status))),
    );
    await t.type('bulk-value-language', 'en');
    t.q('bulk-review').click();
    await t.settle();
    t.q('bulk-confirm').click();
    await t.settle();
    expect(t.q('bulk-error').textContent).toContain(text);
    expect(t.q('bulk-review')).toBeTruthy();
    expect(t.host.saved).toBeNull();
  });

  it('Escape on the confirm step goes back, then closes and returns focus to the trigger', async () => {
    const t = await setup();
    await t.type('bulk-value-language', 'en');
    t.q('bulk-review').click();
    await t.settle();
    await t.key(t.q('bulk-dialog'), 'Escape');
    expect(t.q('bulk-review')).toBeTruthy();
    await t.key(t.q('bulk-dialog'), 'Escape');
    expect(t.el.querySelector('[data-testid="bulk-dialog"]')).toBeNull();
    expect(t.host.closed).toBe(true);
    expect(document.activeElement).toBe(t.trigger);
  });

  it('traps Tab: from the last control it wraps to the first', async () => {
    const t = await setup();
    const dialog = t.q('bulk-dialog');
    const last = t.q('bulk-review');
    last.focus();
    await t.key(last, 'Tab');
    expect(document.activeElement).toBe(
      dialog.querySelector('input:not([disabled]), button:not([disabled])'),
    );
    await t.key(document.activeElement as HTMLElement, 'Tab', true);
    expect(document.activeElement).toBe(last);
  });

  it('Enter in a chip field adds the chip and does not submit', async () => {
    const t = await setup();
    await t.chip('bulk-add-tags', 'a');
    await t.chip('bulk-add-tags', 'A'); // duplicate, ignored
    expect(
      t.q('bulk-dialog').querySelectorAll('[data-testid^="bulk-add-tags-remove-"]').length,
    ).toBe(1);
    expect(bulkEdit).not.toHaveBeenCalled();
  });
});
