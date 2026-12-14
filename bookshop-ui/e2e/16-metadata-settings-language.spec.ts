import AxeBuilder from '@axe-core/playwright';
import { type Locator, type Page, expect, request, test } from '@playwright/test';

import { readFileSync } from 'node:fs';
import { join } from 'node:path';

import { ADMIN, BASE_URL, STUB_URL } from './support/env';

/**
 * Metadata settings and language (feature 004, US7; FR-041, FR-042, FR-043,
 * SC-007).
 *
 * Settings > Metadata: a provider is toggled and the confidence threshold set;
 * the Google Books key is write-only (the page shows "Key set" and the secret
 * is never in the DOM, an input value or the settings response); the status
 * table reflects a stub-forced failure; the priority list reorders from the
 * keyboard, announces the move and persists. Then the language is switched to
 * Deutsch and a translated string is asserted on Account, Books and Metadata,
 * across a reload, with axe clean in both locales. German strings are read
 * from the catalog so the assertions follow it.
 *
 * Runs last (16). The settings it changes are restored in afterAll from a
 * snapshot taken in beforeAll, and the language is switched back to English
 * (the saved storage state is never written, so the locale lives only in the
 * test's browser context). State left behind: one failed Google Books request
 * in the in-memory provider stats; Google Books is back "up" in the stub. The
 * breaker needs five consecutive failures to open, so one forced failure
 * leaves the circuit CLOSED.
 */
const SECRET = 'e2e-secret-key-123';
const LOCALES = join(__dirname, '..', 'src', 'app', 'core', 'i18n', 'locales');

type Catalog = Record<string, string>;

function catalog(locale: 'en' | 'de'): Catalog {
  const out: Catalog = {};
  for (const name of ['app', 'books', 'metadata']) {
    Object.assign(out, JSON.parse(readFileSync(join(LOCALES, locale, `${name}.json`), 'utf8')));
  }
  return out;
}

const EN = catalog('en');
const DE = catalog('de');

interface Settings {
  metadata: {
    providers: { id: string; enabled: boolean; rateLimitPerSec: number; apiKeySet: boolean }[];
    fieldPriority: Record<string, string[]>;
    autoEnrichNewBooks: boolean;
    autoApplyThreshold: number;
    defaultReplaceMode: string;
  };
}

test.describe.configure({ mode: 'serial' });

// One login for the file: the login rate limit is 10 a minute per address.
let accessToken = '';
let original: Settings['metadata'] | null = null;

async function api<T>(path: string, init?: { method?: string; data?: unknown }): Promise<T> {
  const ctx = await request.newContext({ baseURL: BASE_URL });
  try {
    const res = await ctx.fetch(`/api/v1${path}`, {
      method: init?.method ?? 'GET',
      data: init?.data,
      headers: { Authorization: `Bearer ${accessToken}` },
    });
    expect(
      res.ok(),
      `${init?.method ?? 'GET'} ${path} -> ${res.status()} ${await res.text()}`,
    ).toBe(true);
    return (await res.json()) as T;
  } finally {
    await ctx.dispose();
  }
}

async function restoreSettings(): Promise<void> {
  if (!original) return;
  await api('/settings', {
    method: 'PUT',
    data: {
      metadata: {
        providers: original.providers.map((p) => ({
          id: p.id,
          enabled: p.enabled,
          rateLimitPerSec: p.rateLimitPerSec,
          // The key is write-only: it can be cleared but not put back.
          ...(p.apiKeySet || p.id !== 'googlebooks' ? {} : { apiKey: '' }),
        })),
        fieldPriority: original.fieldPriority,
        autoEnrichNewBooks: original.autoEnrichNewBooks,
        autoApplyThreshold: original.autoApplyThreshold,
        defaultReplaceMode: original.defaultReplaceMode,
      },
    },
  });
}

test.beforeAll(async () => {
  const ctx = await request.newContext({ baseURL: BASE_URL });
  const res = await ctx.post('/api/v1/auth/login', {
    data: { username: ADMIN.username, password: ADMIN.password },
  });
  expect(res.ok()).toBe(true);
  accessToken = ((await res.json()) as { accessToken: string }).accessToken;
  await ctx.dispose();
  original = (await api<Settings>('/settings')).metadata;
});

test.afterAll(async () => {
  try {
    await restoreSettings();
  } finally {
    const ctx = await request.newContext();
    await ctx.post(`${STUB_URL}/__control/googlebooks?mode=up`);
    await ctx.post(`${STUB_URL}/__control/openlibrary?mode=up`);
    await ctx.dispose();
  }
});

const section = (page: Page): Locator => page.getByTestId('settings-metadata');
const save = (page: Page): Locator => page.getByTestId('metadata-save');

async function openSettings(page: Page) {
  await page.goto('/settings');
  await expect(section(page)).toBeVisible();
  await expect(page.getByTestId('provider-status-table')).toBeVisible();
}

async function saveSettings(page: Page) {
  const done = page.waitForResponse(
    (r) => r.url().endsWith('/api/v1/settings') && r.request().method() === 'PUT',
  );
  await save(page).click();
  const res = await done;
  expect(res.ok()).toBe(true);
  await expect(page.getByTestId('metadata-saved')).toBeVisible();
  return res;
}

async function axe(page: Page) {
  const results = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
    .analyze();
  return results.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical');
}

async function setStub(id: 'openlibrary' | 'googlebooks', mode: 'up' | 'down') {
  const ctx = await request.newContext();
  const res = await ctx.post(`${STUB_URL}/__control/${id}?mode=${mode}`);
  expect(res.ok()).toBe(true);
  await ctx.dispose();
}

test.describe('Settings > Metadata', () => {
  test('toggles a provider and sets the threshold, and both persist', async ({ page }) => {
    await openSettings(page);

    const enabled = page.getByTestId('provider-openlibrary-enabled');
    await expect(enabled).toBeChecked();
    await enabled.uncheck();
    await page.getByTestId('metadata-threshold').fill('77');
    await saveSettings(page);

    await page.reload();
    await expect(section(page)).toBeVisible();
    await expect(page.getByTestId('provider-openlibrary-enabled')).not.toBeChecked();
    await expect(page.getByTestId('provider-googlebooks-enabled')).toBeChecked();
    await expect(page.getByTestId('metadata-threshold')).toHaveValue('77');
    await expect(page.getByTestId('status-openlibrary')).toContainText('Disabled');

    // Put the provider back; the threshold stays until afterAll.
    await page.getByTestId('provider-openlibrary-enabled').check();
    await saveSettings(page);
    await page.reload();
    await expect(page.getByTestId('provider-openlibrary-enabled')).toBeChecked();
    await expect(page.getByTestId('metadata-threshold')).toHaveValue('77');
  });

  test('the API key is write-only: "Key set" shows and the secret is never in the page', async ({
    page,
  }) => {
    await openSettings(page);

    const input = page.getByTestId('provider-googlebooks-key-input');
    await expect(input).toHaveAttribute('type', 'password');
    await input.fill(SECRET);
    const res = await saveSettings(page);
    expect(await res.text()).not.toContain(SECRET);

    const assertSecretAbsent = async () => {
      await expect(page.getByTestId('provider-googlebooks-key-set')).toHaveText(
        EN['metadata.settings.key.set'],
      );
      await expect(page.getByTestId('provider-googlebooks-key-input')).toHaveCount(0);
      expect(await page.content()).not.toContain(SECRET);
      const values = await page.evaluate(() =>
        Array.from(document.querySelectorAll('input, textarea, select')).map(
          (el) => (el as HTMLInputElement).value,
        ),
      );
      expect(values.join('\n')).not.toContain(SECRET);
      const stored = await page.request.get('/api/v1/settings', {
        headers: { Authorization: `Bearer ${accessToken}` },
      });
      expect(stored.ok()).toBe(true);
      const body = await stored.text();
      expect(body).not.toContain(SECRET);
      const parsed = JSON.parse(body) as Settings;
      expect(parsed.metadata.providers.find((p) => p.id === 'googlebooks')?.apiKeySet).toBe(true);
    };

    await assertSecretAbsent();
    await page.reload();
    await expect(section(page)).toBeVisible();
    await assertSecretAbsent();

    // Clear it again (a pending clear is undoable, then applied on Save).
    await page.getByTestId('provider-googlebooks-key-clear').click();
    await expect(page.getByTestId('provider-googlebooks-key-pending')).toBeVisible();
    await page.getByTestId('provider-googlebooks-key-undo').click();
    await expect(page.getByTestId('provider-googlebooks-key-set')).toBeVisible();
    await page.getByTestId('provider-googlebooks-key-clear').click();
    await saveSettings(page);
    await expect(page.getByTestId('provider-googlebooks-key-input')).toBeVisible();
    await expect(page.getByTestId('provider-googlebooks-key-set')).toHaveCount(0);
  });

  test('the status table reflects a stub-forced failure', async ({ page }) => {
    await openSettings(page);
    const row = page.getByTestId('status-googlebooks');
    await expect(row).toBeVisible();
    await expect(page.getByTestId('status-openlibrary')).toBeVisible();
    const failures = async () => Number(await row.locator('td').last().innerText());
    const before = await failures();

    await setStub('googlebooks', 'down');
    try {
      const list = await api<{ content: { id: number }[] }>('/books?size=1');
      const bookId = list.content[0].id;
      const out = await api<{ providers: { id: string; status: string }[] }>(
        `/books/${bookId}/metadata/candidates`,
        { method: 'POST', data: {} },
      );
      expect(out.providers.find((p) => p.id === 'googlebooks')?.status).toBe('UNAVAILABLE');

      await page.getByTestId('provider-status-refresh').click();
      await expect.poll(failures).toBeGreaterThan(before);
      // The last-error cell now names a time instead of "Never".
      await expect(row.locator('td').nth(2).locator('time')).toBeVisible();
      // The circuit is a known state either way (one failure does not open it).
      await expect(page.getByTestId('status-googlebooks-circuit')).toHaveText(
        new RegExp(
          `^(${EN['metadata.settings.status.circuit.CLOSED']}|${EN['metadata.settings.status.circuit.OPEN']})$`,
        ),
      );
      await expect(page.getByTestId('status-openlibrary-circuit')).toHaveText(
        EN['metadata.settings.status.circuit.CLOSED'],
      );
    } finally {
      await setStub('googlebooks', 'up');
    }
  });

  test('reorders the priority from the keyboard, announces it and persists', async ({ page }) => {
    await openSettings(page);

    const item = (i: number) => page.getByTestId(`priority-title-item-${i}`);
    const name = (i: number) => item(i).locator('.name');
    const first = (await name(0).innerText()).trim();
    const second = (await name(1).innerText()).trim();
    expect(first).not.toBe(second);

    // Focus the first item's Move down button and press Enter.
    const down = item(0).getByRole('button', { name: /^Move down /, exact: false });
    await expect(down).toHaveAccessibleName(`Move down ${first} in Title priority`);
    await down.focus();
    await expect(down).toBeFocused();
    await page.keyboard.press('Enter');

    await expect(name(0)).toHaveText(second);
    await expect(name(1)).toHaveText(first);
    await expect(page.getByTestId('metadata-settings-live')).toContainText(
      `Moved ${first} to position 2 of 2 in Title priority`,
    );
    // The pressed button followed the item (now last, so focus fell back to its Move up).
    await expect(item(1).getByRole('button', { name: /^Move up /, exact: false })).toBeFocused();

    await saveSettings(page);
    await page.reload();
    await expect(section(page)).toBeVisible();
    await expect(name(0)).toHaveText(second);
    await expect(name(1)).toHaveText(first);

    // Move it back with Space, and save.
    const up = item(1).getByRole('button', { name: /^Move up /, exact: false });
    await up.focus();
    await page.keyboard.press('Space');
    await expect(name(0)).toHaveText(first);
    await expect(name(1)).toHaveText(second);
    await saveSettings(page);
    await page.reload();
    await expect(name(0)).toHaveText(first);
  });
});

test.describe('Language', () => {
  test('switches to Deutsch, persists across reload, and axe is clean in both locales', async ({
    page,
  }) => {
    try {
      // English first, so the baseline is known.
      await page.goto('/account');
      await expect(page.getByTestId('language-section')).toBeVisible();
      await expect(
        page.getByRole('heading', { name: EN['app.account.changePassword'] }),
      ).toBeVisible();
      expect(await axe(page)).toEqual([]);
      await openSettings(page);
      expect(await axe(page)).toEqual([]);

      // Switch on Account.
      await page.goto('/account');
      await page.getByTestId('language-select').selectOption('de');
      await expect(page.getByTestId('language-live')).toContainText(
        DE['app.account.language.changed'].replace('{language}', 'Deutsch'),
      );
      await expect(page.locator('html')).toHaveAttribute('lang', 'de');
      await expect(
        page.getByRole('heading', { name: DE['app.account.changePassword'], level: 2 }),
      ).toBeVisible();
      expect(await page.evaluate(() => localStorage.getItem('bookshop.locale'))).toBe('de');

      const german = async () => {
        // Account.
        await page.goto('/account');
        await expect(
          page.getByRole('heading', { name: DE['app.account.capabilities'], level: 2 }),
        ).toBeVisible();
        await expect(page.getByTestId('language-select')).toHaveValue('de');
        // Books.
        await page.goto('/books');
        await expect(
          page.getByRole('heading', { name: DE['books.list.heading.all'], level: 1 }),
        ).toBeVisible();
        // Metadata: settings section and review screen.
        await page.goto('/settings');
        await expect(
          section(page).getByRole('heading', { name: DE['metadata.settings.title'], level: 2 }),
        ).toBeVisible();
        await expect(page.getByTestId('provider-status-table')).toBeVisible();
        await page.goto('/metadata/review');
        await expect(
          page.getByRole('heading', { name: DE['metadata.review.title'], level: 1 }),
        ).toBeVisible();
      };

      await german();
      // Persisted: a hard reload on each screen is still German.
      await page.reload();
      await expect(
        page.getByRole('heading', { name: DE['metadata.review.title'], level: 1 }),
      ).toBeVisible();
      await german();

      // axe in German on the three screens.
      for (const path of ['/account', '/books', '/settings', '/metadata/review']) {
        await page.goto(path);
        await expect(page.locator('html')).toHaveAttribute('lang', 'de');
        await expect(page.getByRole('heading', { level: 1 }).first()).toBeVisible();
        if (path === '/settings')
          await expect(page.getByTestId('provider-status-table')).toBeVisible();
        expect(await axe(page), `axe (de) on ${path}`).toEqual([]);
      }
    } finally {
      // Back to English, whatever happened.
      await page.goto('/account');
      await page.getByTestId('language-select').selectOption('en');
      await expect(page.locator('html')).toHaveAttribute('lang', 'en');
      await expect(
        page.getByRole('heading', { name: EN['app.account.changePassword'], level: 2 }),
      ).toBeVisible();
      await page.reload();
      await expect(page.getByTestId('language-select')).toHaveValue('en');
      expect(await page.evaluate(() => localStorage.getItem('bookshop.locale'))).toBe('en');
    }
  });
});
