import { DOCUMENT } from '@angular/common';
import { inject, Injectable, signal } from '@angular/core';

import { EN, type Catalog } from './locales/en';
import { DE } from './locales/de';

export type LocaleId = 'en' | 'de';

export const LOCALE_STORAGE_KEY = 'bookshop.locale';
export const SUPPORTED_LOCALES: readonly LocaleId[] = ['en', 'de'];

const CATALOGS: Record<LocaleId, Catalog> = { en: EN, de: DE };

function isLocale(v: unknown): v is LocaleId {
  return v === 'en' || v === 'de';
}

/** `de`, `de-DE`, `de-AT` map to `de`; anything else to `en`. */
export function localeFromLanguage(lang: string | undefined | null): LocaleId {
  return lang && /^de(?:[-_]|$)/i.test(lang) ? 'de' : 'en';
}

/** Dependency-free runtime lookup. A key missing in the active locale falls back to English. */
@Injectable({ providedIn: 'root' })
export class I18nService {
  private readonly doc = inject(DOCUMENT);

  /** Active locale. Read inside templates/computed so the `t` pipe re-renders on change. */
  readonly locale = signal<LocaleId>(this.resolve());

  constructor() {
    this.applyHtmlLang(this.locale());
  }

  /** Switch locale at runtime, persist the choice and update `<html lang>`. */
  setLocale(id: LocaleId): void {
    if (!isLocale(id)) return;
    this.locale.set(id);
    try {
      localStorage.setItem(LOCALE_STORAGE_KEY, id);
    } catch {
      // storage unavailable: the choice lasts for this session only
    }
    this.applyHtmlLang(id);
  }

  /** Resolve `key`, substituting `{name}` placeholders. A missing key renders as the key itself. */
  t(key: string, params?: Record<string, string | number>): string {
    // Reading the signal makes callers (computed, templates) re-evaluate on a locale change.
    const template = CATALOGS[this.locale()][key] ?? EN[key] ?? key;
    if (!params) return template;
    return template.replace(/\{(\w+)\}/g, (match, name: string) =>
      name in params ? String(params[name]) : match,
    );
  }

  private resolve(): LocaleId {
    try {
      const stored = localStorage.getItem(LOCALE_STORAGE_KEY);
      if (isLocale(stored)) return stored;
    } catch {
      // ignore
    }
    const nav = typeof navigator === 'undefined' ? undefined : navigator.language;
    return localeFromLanguage(nav);
  }

  private applyHtmlLang(id: LocaleId): void {
    this.doc.documentElement.lang = id;
  }
}
