import AxeBuilder from '@axe-core/playwright';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { type Locator, type Page, expect, request } from '@playwright/test';

import { ADMIN, BASE_URL } from './env';

/**
 * Shared helpers of the duplicate-review specs (feature 006, T033): catalogs,
 * axe, the language switch, library and user set-up through the UI, and the
 * handful of API reads the specs need for ids.
 */
const LOCALES = join(__dirname, '..', '..', 'src', 'app', 'core', 'i18n', 'locales');

export type Catalog = Record<string, string>;
export type Locale = 'en' | 'de';

function catalog(locale: Locale): Catalog {
  const out: Catalog = {};
  for (const name of [
    'app',
    'admin',
    'books',
    'duplicates',
    'duplicates-copies',
    'duplicates-health',
  ]) {
    Object.assign(out, JSON.parse(readFileSync(join(LOCALES, locale, `${name}.json`), 'utf8')));
  }
  return out;
}

export const CATALOG: Record<Locale, Catalog> = { en: catalog('en'), de: catalog('de') };

export function fill(text: string, values: Record<string, string | number>): string {
  return text.replace(/\{(\w+)\}/g, (_, key: string) => String(values[key]));
}

/** Serious and critical axe violations under WCAG 2.0/2.1 A and AA. */
export async function axe(page: Page) {
  const results = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
    .analyze();
  return results.violations
    .filter((v) => v.impact === 'serious' || v.impact === 'critical')
    .map((v) => ({ id: v.id, impact: v.impact, nodes: v.nodes.map((n) => n.target.join(' ')) }));
}

/** Switches the UI language the way a person does: Account > Language. */
export async function setLocale(page: Page, locale: Locale): Promise<void> {
  await page.goto('/account');
  await expect(page.getByTestId('language-section')).toBeVisible();
  await page.getByTestId('language-select').selectOption(locale);
  await expect(page.locator('html')).toHaveAttribute('lang', locale);
}

/** Creates a library over a folder under the library root, through the UI. */
export async function createLibrary(
  page: Page,
  T: Catalog,
  name: string,
  folder: string,
): Promise<void> {
  await page.goto('/libraries/new');
  await page.getByLabel(T['admin.libraries.form.name'], { exact: true }).fill(name);
  await page.locator('.path-row input').fill(folder);
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(/\/libraries$/);
}

/** The library card on the Libraries page. */
export function libraryCard(page: Page, name: string): Locator {
  return page
    .locator('li.card')
    .filter({ has: page.getByRole('heading', { name, level: 2, exact: true }) });
}

/** Reads a library's id from its "Settings" link on the Libraries page. */
export async function libraryIdOf(page: Page, T: Catalog, name: string): Promise<number> {
  await page.goto('/libraries');
  const href = await libraryCard(page, name)
    .getByRole('link', { name: T['admin.libraries.settings'], exact: true })
    .getAttribute('href');
  const match = /\/libraries\/(\d+)/.exec(href ?? '');
  expect(match, `library id in ${href}`).not.toBeNull();
  return Number(match![1]);
}

/** Creates a user with the given capabilities and library, through the UI (English). */
export async function createUser(
  page: Page,
  user: { username: string; password: string },
  libraryName: string,
  capabilityLabels: readonly string[] = [],
): Promise<void> {
  await page.goto('/users/new');
  await page.getByLabel('Username').fill(user.username);
  await page.getByLabel('Password').fill(user.password);
  for (const label of capabilityLabels) {
    await page.getByRole('checkbox', { name: label, exact: true }).check();
  }
  await page.getByRole('checkbox', { name: libraryName, exact: true }).check();
  await page.getByRole('button', { name: 'Create user' }).click();
  await expect(page).toHaveURL(/\/users$/);
}

/** Signs in through the form. The page must carry no session. */
export async function signIn(
  page: Page,
  user: { username: string; password: string },
): Promise<void> {
  await page.goto('/login');
  await page.getByLabel('Username').fill(user.username);
  await page.getByLabel('Password').fill(user.password);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page).toHaveURL(/\/books$/);
}

/** Deletes a library through the UI when it exists (English). */
export async function deleteLibrary(page: Page, name: string): Promise<void> {
  const en = CATALOG.en;
  await page.goto('/libraries');
  const link = page.getByRole('link', { name, exact: true });
  if ((await link.count()) === 0) return;
  await link.click();
  await page.getByRole('button', { name: en['admin.libraries.form.delete'] }).click();
  await page
    .getByRole('button', { name: en['admin.libraries.form.delete.confirm'], exact: true })
    .click();
  await expect(page).toHaveURL(/\/libraries$/);
}

/** Logs in over HTTP and returns the access token. */
export async function apiToken(
  user: { username: string; password: string } = ADMIN,
): Promise<string> {
  const ctx = await request.newContext({ baseURL: BASE_URL });
  try {
    const res = await ctx.post('/api/v1/auth/login', {
      data: { username: user.username, password: user.password },
    });
    expect(res.ok(), `login ${user.username} -> ${res.status()}`).toBe(true);
    return ((await res.json()) as { accessToken: string }).accessToken;
  } finally {
    await ctx.dispose();
  }
}

/** One authorised API call; returns status and parsed JSON body (null when empty). */
export async function api(
  token: string,
  path: string,
  init?: { method?: string; data?: unknown },
): Promise<{ status: number; body: unknown }> {
  const ctx = await request.newContext({ baseURL: BASE_URL });
  try {
    const res = await ctx.fetch(`/api/v1${path}`, {
      method: init?.method ?? 'GET',
      data: init?.data,
      headers: { Authorization: `Bearer ${token}` },
    });
    const text = await res.text();
    return { status: res.status(), body: text ? JSON.parse(text) : null };
  } finally {
    await ctx.dispose();
  }
}

/** Presses Tab until the locator holds focus; fails when it is never reached. */
export async function tabTo(page: Page, target: Locator, max = 120): Promise<void> {
  for (let i = 0; i < max; i++) {
    if (await target.evaluate((el) => el === document.activeElement).catch(() => false)) return;
    await page.keyboard.press('Tab');
  }
  await expect(target, `Tab reaches the control within ${max} presses`).toBeFocused();
}
