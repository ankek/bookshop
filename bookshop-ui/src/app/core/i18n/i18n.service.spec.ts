import { TestBed } from '@angular/core/testing';
import { beforeEach, describe, expect, it } from 'vitest';

import { I18nService, LOCALE_STORAGE_KEY, localeFromLanguage } from './i18n.service';
import { DE } from './locales/de';
import { TranslatePipe } from './translate.pipe';

describe('I18nService', () => {
  const service = TestBed.inject(I18nService);

  it('defaults to English', () => {
    expect(service.locale()).toBe('en');
  });

  it('looks up a catalog key', () => {
    expect(service.t('common.close')).toBe('Close');
  });

  it('falls back to the key itself when it is missing', () => {
    expect(service.t('nope.missing')).toBe('nope.missing');
  });

  it('substitutes params and leaves unknown placeholders intact', () => {
    // No catalog entry has params yet, so exercise the substitution via the key-as-template fallback.
    expect(service.t('{n} of {total} of {x}', { n: 2, total: 5 })).toBe('2 of 5 of {x}');
  });

  it('TranslatePipe delegates to the service', () => {
    const pipe = TestBed.runInInjectionContext(() => new TranslatePipe());
    expect(pipe.transform('common.retry')).toBe('Retry');
  });
});

describe('I18nService locale handling', () => {
  beforeEach(() => localStorage.removeItem(LOCALE_STORAGE_KEY));

  it('maps navigator languages', () => {
    expect(localeFromLanguage('de')).toBe('de');
    expect(localeFromLanguage('de-DE')).toBe('de');
    expect(localeFromLanguage('de-AT')).toBe('de');
    expect(localeFromLanguage('en-US')).toBe('en');
    expect(localeFromLanguage('fr')).toBe('en');
    expect(localeFromLanguage('deu')).toBe('en');
    expect(localeFromLanguage(undefined)).toBe('en');
  });

  it('setLocale switches, persists and sets <html lang>', () => {
    const svc = TestBed.inject(I18nService);
    svc.setLocale('de');
    expect(svc.locale()).toBe('de');
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe('de');
    expect(document.documentElement.lang).toBe('de');
    svc.setLocale('en');
    expect(document.documentElement.lang).toBe('en');
  });

  it('falls back to English for keys missing in de', () => {
    // Remove one key from the German catalog for this test only, so the
    // fallback stays covered however complete the real catalog becomes.
    const key = 'common.close';
    const de = DE as Record<string, string>; // same object, test-only write
    const saved = de[key];
    delete de[key];
    try {
      const svc = TestBed.inject(I18nService);
      svc.setLocale('de');
      expect(svc.t(key)).toBe('Close');
      expect(svc.t('no.such.key')).toBe('no.such.key');
      svc.setLocale('en');
    } finally {
      if (saved !== undefined) de[key] = saved;
    }
  });

  it('a stored choice wins over navigator.language', () => {
    localStorage.setItem(LOCALE_STORAGE_KEY, 'de');
    TestBed.resetTestingModule();
    expect(TestBed.inject(I18nService).locale()).toBe('de');
    localStorage.removeItem(LOCALE_STORAGE_KEY);
    TestBed.resetTestingModule();
    expect(TestBed.inject(I18nService).locale()).toBe(localeFromLanguage(navigator.language));
  });
});
