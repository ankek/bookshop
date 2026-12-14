import { TestBed } from '@angular/core/testing';
import { Subject, of, throwError } from 'rxjs';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ApiError } from '../../core/api/api';
import { MetadataService } from '../../core/services/metadata.service';
import { CoverActions } from './cover-actions.component';

const RESULT = { bookId: 7, coverUpdatedAt: '2026-11-01T00:00:00Z' };

describe('CoverActions', () => {
  const uploadCover = vi.fn();
  const fetchCover = vi.fn();
  const generateCover = vi.fn();

  function setup() {
    TestBed.resetTestingModule();
    uploadCover.mockReset();
    fetchCover.mockReset();
    generateCover.mockReset();
    TestBed.configureTestingModule({
      providers: [
        { provide: MetadataService, useValue: { uploadCover, fetchCover, generateCover } },
      ],
    });
    const fixture = TestBed.createComponent(CoverActions);
    fixture.componentRef.setInput('bookId', 7);
    const changed: unknown[] = [];
    fixture.componentInstance.changed.subscribe((r) => changed.push(r));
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
    return { fixture, el, q, changed, settle };
  }

  const file = (type = 'image/png', size = 10, name = 'c.png') => {
    const f = new File([new Uint8Array(1)], name, { type });
    Object.defineProperty(f, 'size', { value: size });
    return f;
  };

  function choose(t: ReturnType<typeof setup>, f: File) {
    const input = t.q<HTMLInputElement>('cover-file');
    Object.defineProperty(input, 'files', { value: [f], configurable: true });
    input.dispatchEvent(new Event('change'));
    t.fixture.detectChanges();
  }

  beforeEach(() => {
    document.body.innerHTML = '';
  });

  it('opens a labelled modal dialog on Upload and focuses the selected tab', async () => {
    const t = setup();
    expect(t.q('cover-dialog')).toBeNull();
    t.q('cover-open').click();
    await t.settle();
    const dialog = t.q('cover-dialog');
    expect(dialog.getAttribute('role')).toBe('dialog');
    expect(dialog.getAttribute('aria-modal')).toBe('true');
    expect(document.activeElement).toBe(t.q('cover-tab-upload'));
  });

  it('rejects a wrong type and an oversize file client-side, without calling the server', async () => {
    const t = setup();
    t.q('cover-open').click();
    await t.settle();
    choose(t, file('image/gif', 10, 'c.gif'));
    expect(t.q('cover-error-upload').textContent).toContain('JPEG, PNG or WebP');
    choose(t, file('image/png', 10 * 1024 * 1024 + 1));
    expect(t.q('cover-error-upload').textContent).toContain('larger than 10 MB');
    expect(uploadCover).not.toHaveBeenCalled();
    expect(t.q('cover-upload-use')).toBeNull();
  });

  it('previews a valid file and only commits on "Use this cover"', async () => {
    const t = setup();
    uploadCover.mockReturnValue(of(RESULT));
    t.q('cover-open').click();
    await t.settle();
    choose(t, file());
    expect(uploadCover).not.toHaveBeenCalled();
    t.q('cover-upload-use').click();
    await t.settle();
    expect(uploadCover).toHaveBeenCalledWith(7, expect.any(File));
    expect(t.changed).toEqual([RESULT]);
    expect(t.q('cover-dialog')).toBeNull();
    expect(document.activeElement).toBe(t.q('cover-open'));
  });

  it('accepts a dropped file', async () => {
    const t = setup();
    t.q('cover-open').click();
    await t.settle();
    const drop = new Event('drop', { cancelable: true }) as Event & { dataTransfer: unknown };
    drop.dataTransfer = { files: [file()] };
    t.q('cover-drop').dispatchEvent(drop);
    t.fixture.detectChanges();
    expect(t.q('cover-upload-use')).not.toBeNull();
  });

  it.each([
    ['COVER_INVALID_IMAGE', 'not a valid JPEG'],
    ['COVER_FETCH_FAILED', 'could not be fetched'],
    ['COVER_URL_FORBIDDEN', 'not allowed'],
  ])('maps %s to its message in the URL tab and keeps the dialog open', async (code, text) => {
    const t = setup();
    fetchCover.mockReturnValue(throwError(() => new ApiError(code as never, 'x', 422)));
    t.q('cover-open').click();
    await t.settle();
    t.q('cover-tab-url').click();
    t.fixture.detectChanges();
    const input = t.q<HTMLInputElement>('cover-url');
    input.value = 'https://example.com/c.jpg';
    input.dispatchEvent(new Event('input'));
    t.q('cover-url-fetch').click();
    await t.settle();
    expect(fetchCover).toHaveBeenCalledWith(7, 'https://example.com/c.jpg');
    const region = t.q('cover-error-url');
    expect(region.getAttribute('role')).toBe('alert');
    expect(region.textContent).toContain(text);
    expect(t.q('cover-dialog')).not.toBeNull();
    expect(t.changed).toEqual([]);
  });

  it('rejects a non-http URL before calling the server', async () => {
    const t = setup();
    t.q('cover-open').click();
    await t.settle();
    t.q('cover-tab-url').click();
    t.fixture.detectChanges();
    const input = t.q<HTMLInputElement>('cover-url');
    input.value = 'ftp://example.com/c.jpg';
    input.dispatchEvent(new Event('input'));
    t.q('cover-url-fetch').click();
    t.fixture.detectChanges();
    expect(fetchCover).not.toHaveBeenCalled();
    expect(t.q('cover-error-url').textContent).toContain('http or https');
  });

  it('Generate needs an explicit confirm click and disables it while busy', async () => {
    const t = setup();
    const pending = new Subject<typeof RESULT>();
    generateCover.mockReturnValue(pending);
    t.q('cover-open').click();
    await t.settle();
    t.q('cover-tab-generate').click();
    t.fixture.detectChanges();
    expect(generateCover).not.toHaveBeenCalled();
    t.q('cover-generate-use').click();
    t.fixture.detectChanges();
    expect(t.q<HTMLButtonElement>('cover-generate-use').disabled).toBe(true);
    pending.next(RESULT);
    pending.complete();
    await t.settle();
    expect(t.changed).toEqual([RESULT]);
  });

  it('Escape closes the dialog and restores focus to the trigger', async () => {
    const t = setup();
    t.q('cover-open').click();
    await t.settle();
    t.q('cover-dialog').dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }),
    );
    await t.settle();
    expect(t.q('cover-dialog')).toBeNull();
    expect(document.activeElement).toBe(t.q('cover-open'));
  });

  it('traps Tab and Shift+Tab inside the dialog', async () => {
    const t = setup();
    t.q('cover-open').click();
    await t.settle();
    const press = (shiftKey: boolean) => {
      const ev = new KeyboardEvent('keydown', {
        key: 'Tab',
        shiftKey,
        bubbles: true,
        cancelable: true,
      });
      (document.activeElement as HTMLElement).dispatchEvent(ev);
      return ev;
    };
    t.q('cover-close').focus();
    expect(press(false).defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(t.q('cover-tab-upload'));
    expect(press(true).defaultPrevented).toBe(true);
    expect(document.activeElement).toBe(t.q('cover-close'));
  });

  it('moves between tabs with the arrow keys, Home and End', async () => {
    const t = setup();
    t.q('cover-open').click();
    await t.settle();
    const key = async (k: string) => {
      (document.activeElement as HTMLElement).dispatchEvent(
        new KeyboardEvent('keydown', { key: k, bubbles: true, cancelable: true }),
      );
      await t.settle();
    };
    await key('ArrowRight');
    expect(document.activeElement).toBe(t.q('cover-tab-url'));
    expect(t.q('cover-tab-url').getAttribute('aria-selected')).toBe('true');
    await key('End');
    expect(document.activeElement).toBe(t.q('cover-tab-generate'));
    await key('ArrowRight');
    expect(document.activeElement).toBe(t.q('cover-tab-upload'));
    await key('ArrowLeft');
    expect(document.activeElement).toBe(t.q('cover-tab-generate'));
    await key('Home');
    expect(document.activeElement).toBe(t.q('cover-tab-upload'));
  });
});
