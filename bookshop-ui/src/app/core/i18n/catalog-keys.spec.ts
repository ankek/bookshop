import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';

import { EN, EN_NAMESPACES } from './locales/en';

const SRC_APP = join(process.cwd(), 'src', 'app');

// `'key' | t` / `"key" | t` in templates, and `.t('key'` / ` t('key'` calls in code.
const PIPE_USE = /(['"])([\w.-]+)\1\s*\|\s*t\b/g;
const CALL_USE = /(?:^|[^\w$])(?:this\.)?(?:i18n\.)?t\(\s*(['"`])([\w.-]+)\1/g;

/** Every translation key referenced by the given source text. */
export function extractKeys(source: string, kind: 'html' | 'ts'): string[] {
  const keys = new Set<string>();
  const patterns = kind === 'html' ? [PIPE_USE] : [PIPE_USE, CALL_USE];
  for (const re of patterns) {
    for (const m of source.matchAll(new RegExp(re.source, re.flags))) keys.add(m[2]);
  }
  return [...keys];
}

function walk(dir: string, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) walk(path, out);
    else out.push(path);
  }
  return out;
}

describe('extractKeys (detector)', () => {
  it('finds pipe keys in templates', () => {
    const html = `<h1>{{ 'audit.title' | t }}</h1><p>{{ "watch.mode.poll" | t: { n: 1 } }}</p>`;
    expect(extractKeys(html, 'html').sort()).toEqual(['audit.title', 'watch.mode.poll']);
  });

  it('finds t() calls in code and ignores unrelated identifiers', () => {
    const ts = `a = this.i18n.t('logs.empty'); b = t("logs.title"); c = split('x.y'); d = fmt('no.match');`;
    expect(extractKeys(ts, 'ts').sort()).toEqual(['logs.empty', 'logs.title']);
  });

  it('finds nothing in text without keys', () => {
    expect(extractKeys('<p>Hello</p>', 'html')).toEqual([]);
  });
});

describe('catalog coverage', () => {
  it('every key used in src templates and code exists in the merged English catalog', () => {
    const missing: string[] = [];
    for (const file of walk(SRC_APP)) {
      if (file.includes(join('core', 'i18n')) || file.endsWith('.spec.ts')) continue;
      const kind = file.endsWith('.html') ? 'html' : file.endsWith('.ts') ? 'ts' : null;
      if (!kind) continue;
      for (const key of extractKeys(readFileSync(file, 'utf8'), kind)) {
        if (!(key in EN)) missing.push(`${file.slice(SRC_APP.length + 1)}: ${key}`);
      }
    }
    expect(missing).toEqual([]);
  });

  it('flags a key that is absent from the catalog', () => {
    const used = extractKeys(`{{ 'definitely.absent' | t }}`, 'html');
    expect(used.filter((k) => !(k in EN))).toEqual(['definitely.absent']);
  });
});

describe('catalog structure', () => {
  it('declares all seventeen namespaces', () => {
    expect(Object.keys(EN_NAMESPACES).sort()).toEqual(
      [
        'admin',
        'app',
        'archives-detail',
        'archives-form',
        'archives-health',
        'audit',
        'books',
        'common',
        'duplicates',
        'duplicates-copies',
        'duplicates-health',
        'formats',
        'logs',
        'metadata',
        'opds',
        'readstatus',
        'watch',
      ].sort(),
    );
  });

  it('no key is defined in two namespaces', () => {
    const seen = new Map<string, string>();
    const dupes: string[] = [];
    for (const [ns, cat] of Object.entries(EN_NAMESPACES)) {
      for (const k of Object.keys(cat)) {
        if (seen.has(k)) dupes.push(`${k}: ${seen.get(k)} + ${ns}`);
        seen.set(k, ns);
      }
    }
    expect(dupes).toEqual([]);
  });
});
