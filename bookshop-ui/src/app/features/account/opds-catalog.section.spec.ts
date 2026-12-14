import { TestBed } from '@angular/core/testing';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { OpdsCatalogSection } from './opds-catalog.section';

function render() {
  TestBed.resetTestingModule();
  TestBed.configureTestingModule({});
  const fixture = TestBed.createComponent(OpdsCatalogSection);
  fixture.detectChanges();
  return { fixture, el: fixture.nativeElement as HTMLElement };
}

describe('OpdsCatalogSection', () => {
  const writeText = vi.fn<(text: string) => Promise<void>>();

  beforeEach(() => {
    writeText.mockReset().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
  });

  afterEach(() => {
    Reflect.deleteProperty(navigator, 'clipboard');
  });

  it('shows the catalog URL at the host root in a readonly labelled input', () => {
    const { el } = render();
    const input = el.querySelector<HTMLInputElement>('#opds-url')!;
    expect(input.value).toBe(location.origin + '/opds/');
    expect(input.readOnly).toBe(true);
    expect(el.querySelector(`label[for="opds-url"]`)?.textContent).toContain('Catalog URL');
  });

  it('explains that the login username and password are used', () => {
    const { el } = render();
    expect(el.textContent).toContain('Use your BookShop username and password in your reader app.');
  });

  it('gives the copy button an accessible name', () => {
    const { el } = render();
    const button = el.querySelector<HTMLButtonElement>('button')!;
    expect(button.getAttribute('aria-label')).toBe('Copy catalog URL');
  });

  it('copies the URL with the Clipboard API and announces it', async () => {
    const { fixture, el } = render();
    el.querySelector<HTMLButtonElement>('button')!.click();
    await fixture.whenStable();
    expect(writeText).toHaveBeenCalledWith(location.origin + '/opds/');
    expect(fixture.componentInstance.announcement()).toBe('Catalog URL copied.');
  });

  it('falls back to selecting the URL when the clipboard refuses', async () => {
    writeText.mockRejectedValue(new Error('denied'));
    const { fixture, el } = render();
    el.querySelector<HTMLButtonElement>('button')!.click();
    await fixture.whenStable();
    expect(fixture.componentInstance.announcement()).toContain('Could not copy');
  });
});
