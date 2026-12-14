import { TestBed } from '@angular/core/testing';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { I18nService, LOCALE_STORAGE_KEY } from '../../core/i18n/i18n.service';
import { LanguageSection } from './language.section';

function fresh(): I18nService {
  TestBed.resetTestingModule();
  return TestBed.inject(I18nService);
}

function mount() {
  const fixture = TestBed.createComponent(LanguageSection);
  fixture.detectChanges();
  const el = fixture.nativeElement as HTMLElement;
  const select = el.querySelector<HTMLSelectElement>('[data-testid="language-select"]')!;
  return { fixture, el, select };
}

describe('LanguageSection', () => {
  beforeEach(() => localStorage.removeItem(LOCALE_STORAGE_KEY));
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    localStorage.removeItem(LOCALE_STORAGE_KEY);
  });

  it('offers English and Deutsch as endonyms with lang attributes and a visible label', () => {
    fresh();
    const { el, select } = mount();
    const options = Array.from(select.options);
    expect(options.map((o) => o.value)).toEqual(['en', 'de']);
    expect(options.map((o) => o.textContent?.trim())).toEqual(['English', 'Deutsch']);
    expect(options[1].getAttribute('lang')).toBe('de');
    expect(el.querySelector('label[for="language-select"]')?.textContent).toContain('Language');
  });

  it('a stored choice wins over the browser language', () => {
    vi.stubGlobal('navigator', { language: 'de-DE' });
    localStorage.setItem(LOCALE_STORAGE_KEY, 'en');
    const service = fresh();
    expect(service.locale()).toBe('en');
    expect(mount().select.value).toBe('en');
  });

  it('de-AT maps to de on first run', () => {
    vi.stubGlobal('navigator', { language: 'de-AT' });
    expect(fresh().locale()).toBe('de');
  });

  it('an unknown language falls back to en', () => {
    vi.stubGlobal('navigator', { language: 'fr-FR' });
    expect(fresh().locale()).toBe('en');
  });

  it('a garbage stored value is ignored', () => {
    vi.stubGlobal('navigator', { language: 'en-US' });
    localStorage.setItem(LOCALE_STORAGE_KEY, 'klingon');
    expect(fresh().locale()).toBe('en');
  });

  it('changing the select applies immediately, persists and sets <html lang>', () => {
    const service = fresh();
    const { fixture, el, select } = mount();
    select.value = 'de';
    select.dispatchEvent(new Event('change'));
    fixture.detectChanges();
    expect(service.locale()).toBe('de');
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('de');
    expect(document.documentElement.lang).toBe('de');
    expect(el.querySelector('[data-testid="language-live"]')?.textContent).toContain('Deutsch');
  });

  it('tolerates a storage failure: the switch still applies for the session', () => {
    const service = fresh();
    const { select } = mount();
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('denied');
    });
    select.value = 'de';
    expect(() => select.dispatchEvent(new Event('change'))).not.toThrow();
    expect(service.locale()).toBe('de');
  });

  it('tolerates a storage read failure on first run', () => {
    vi.stubGlobal('navigator', { language: 'de' });
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
      throw new Error('denied');
    });
    expect(fresh().locale()).toBe('de');
  });
});
