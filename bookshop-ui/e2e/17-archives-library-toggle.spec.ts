import AxeBuilder from '@axe-core/playwright';
import { mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

import { type Page, expect, test } from '@playwright/test';

import { BASE_URL, LIBRARY_ROOT, STORAGE_STATE } from './support/env';
import { minimalEpub, zipDeflated } from './support/zip';

/**
 * The "Scan inside ZIP archives" toggle on the library form (feature 005, US6;
 * FR-045, NFR-015, SC-011), in English and in German.
 *
 * Per locale, one library over its own folder holding one synthetic, deflated
 * ZIP that contains one EPUB:
 *   1. create with the toggle pre-checked (keyboard-only), scan, the zipped book
 *      appears;
 *   2. edit, un-check: the confirm names the archive count, Esc and the cancel
 *      button keep the flag, confirming saves, and "Scan now" is offered (and
 *      the book goes away at that scan);
 *   3. re-check (no confirm), save, scan: the book is back.
 *
 * The folder lives under the shared content root, so the seeded "Home library"
 * (flag off, never scans zips) sees nothing of it. Everything is removed at the
 * end: the library through the UI, the folder from disk. Axe (WCAG 2 A/AA)
 * runs on the form, the confirm dialog, the saved banner and the list.
 */
const LOCALES = join(__dirname, '..', 'src', 'app', 'core', 'i18n', 'locales');

type Catalog = Record<string, string>;
type Locale = 'en' | 'de';

function catalog(locale: Locale): Catalog {
  const out: Catalog = {};
  for (const name of ['app', 'admin', 'books', 'archives-form', 'archives-health']) {
    Object.assign(out, JSON.parse(readFileSync(join(LOCALES, locale, `${name}.json`), 'utf8')));
  }
  return out;
}

const CATALOG: Record<Locale, Catalog> = { en: catalog('en'), de: catalog('de') };

function fill(text: string, values: Record<string, string | number>): string {
  return text.replace(/\{(\w+)\}/g, (_, key: string) => String(values[key]));
}

async function axe(page: Page) {
  // Known, pre-existing finding outside this feature: the folder path inputs
  // on the library form (`.path-row input`) carry no accessible name (axe
  // `label`, critical). They predate feature 005 and are excluded here so the
  // archive controls are still checked; reported in the task notes.
  const results = await new AxeBuilder({ page })
    .exclude('.path-row input')
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
    .analyze();
  return results.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical');
}

/** Switches the UI language the way a person does: Account > Language. */
async function setLocale(page: Page, locale: Locale): Promise<void> {
  await page.goto('/account');
  await expect(page.getByTestId('language-section')).toBeVisible();
  await page.getByTestId('language-select').selectOption(locale);
  await expect(page.locator('html')).toHaveAttribute('lang', locale);
}

for (const locale of ['en', 'de'] as const) {
  const T = CATALOG[locale];
  const NAME = `Zip toggle ${locale}`;
  const FOLDER = `archives-e2e/toggle-${locale}`;
  const TITLE = `Zipped Tale ${locale}`;
  const ZIP = join(LIBRARY_ROOT, FOLDER, `tale-${locale}.zip`);

  test.describe(`Archive toggle on the library form (${locale})`, () => {
    test.describe.configure({ mode: 'serial' });

    test.beforeAll(() => {
      mkdirSync(join(LIBRARY_ROOT, FOLDER), { recursive: true });
      // A loose book keeps the scan's zero-files guard from firing when the flag
      // is turned off (an archive-only library would then abort as unreachable).
      writeFileSync(
        join(LIBRARY_ROOT, FOLDER, `Loose Tale ${locale}.epub`),
        minimalEpub(`Loose Tale ${locale}`, 'Loose Author'),
      );
      writeFileSync(
        ZIP,
        zipDeflated([{ name: `${TITLE}.epub`, body: minimalEpub(TITLE, 'Archive Author') }]),
      );
    });

    test.afterAll(async ({ browser }) => {
      // Remove the library through the UI, then the folder. A fresh context is
      // English, whatever locale the tests used.
      const context = await browser.newContext({
        baseURL: BASE_URL,
        storageState: STORAGE_STATE,
      });
      const page = await context.newPage();
      try {
        await page.goto('/libraries');
        const link = page.getByRole('link', { name: NAME, exact: true });
        if ((await link.count()) > 0) {
          await link.click();
          await page
            .getByRole('button', { name: CATALOG.en['admin.libraries.form.delete'] })
            .click();
          await page
            .getByRole('button', {
              name: CATALOG.en['admin.libraries.form.delete.confirm'],
              exact: true,
            })
            .click();
          await expect(page).toHaveURL(/\/libraries$/);
        }
      } finally {
        await context.close();
        rmSync(join(LIBRARY_ROOT, FOLDER), { recursive: true, force: true });
      }
    });

    /** Polls the Books list until the zipped book is (or is not) there. */
    async function expectBook(page: Page, present: boolean): Promise<void> {
      await expect(async () => {
        await page.goto('/books');
        await expect(page.getByRole('heading', { level: 1 }).first()).toBeVisible();
        await expect(page.locator('.grid .title').filter({ hasText: TITLE })).toHaveCount(
          present ? 1 : 0,
          { timeout: 3_000 },
        );
      }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });
    }

    function card(page: Page) {
      return page
        .locator('li.card')
        .filter({ has: page.getByRole('heading', { name: NAME, level: 2 }) });
    }

    test('creates a library with the toggle pre-checked and the zipped book appears', async ({
      page,
    }) => {
      test.setTimeout(120_000);
      await setLocale(page, locale);

      await page.goto('/libraries/new');
      const toggle = page.getByRole('checkbox', { name: T['archives.form.toggle'] });
      await expect(toggle).toBeVisible();
      // On by default for a new library, and the help lines describe it.
      await expect(toggle).toBeChecked();
      await expect(toggle).toHaveAttribute('aria-describedby', 'archives-help');
      await expect(page.locator('#archives-help')).toContainText(T['archives.form.help.kept']);
      await expect(page.locator('#archives-help')).toContainText(T['archives.form.help.never']);
      expect(await axe(page), `axe (${locale}) on the new library form`).toEqual([]);

      await page.getByLabel(T['admin.libraries.form.name'], { exact: true }).fill(NAME);
      await page.locator('.path-row input').fill(FOLDER);

      // Keyboard-only: the toggle responds to Space, and creating a new library
      // never asks for confirmation when it is un-checked.
      await toggle.focus();
      await page.keyboard.press('Space');
      await expect(toggle).not.toBeChecked();
      await expect(page.getByRole('dialog')).toHaveCount(0);
      await page.keyboard.press('Space');
      await expect(toggle).toBeChecked();

      // Enter in the name field submits the form.
      await page.getByLabel(T['admin.libraries.form.name'], { exact: true }).focus();
      await page.keyboard.press('Enter');
      await expect(page).toHaveURL(/\/libraries$/);
      await expect(card(page)).toBeVisible();

      await card(page).getByRole('button', { name: T['admin.libraries.scanNow'] }).click();
      await expectBook(page, true);

      // The list shows the archive section for this library, and axe is clean.
      await page.goto('/libraries');
      await expect(
        card(page).getByRole('region', { name: T['archives.health.title'] }),
      ).toBeVisible({ timeout: 15_000 });
      expect(await axe(page), `axe (${locale}) on the library list`).toEqual([]);
    });

    test('un-checking asks first: Esc and cancel keep it, confirm saves and offers Scan now', async ({
      page,
    }) => {
      test.setTimeout(120_000);
      await setLocale(page, locale);

      // The list proves the archive count before the form is opened.
      await page.goto('/libraries');
      await expect(
        card(page).getByText(fill(T['archives.health.count.archives'], { count: 1 })),
      ).toBeVisible({
        timeout: 15_000,
      });
      await card(page).getByRole('link', { name: NAME, exact: true }).click();

      const toggle = page.getByRole('checkbox', { name: T['archives.form.toggle'] });
      await expect(toggle).toBeChecked();
      const dialog = page.getByRole('dialog', { name: T['archives.form.confirm.title'] });
      const cancel = dialog.getByRole('button', { name: T['archives.form.confirm.cancel'] });
      const accept = dialog.getByRole('button', { name: T['archives.form.confirm.accept'] });

      // Space opens the confirm; its body names the archive count. The health
      // request may still be in flight on a slow machine, so retry until the
      // count (not the generic wording) is shown.
      const body = fill(T['archives.form.confirm.bodyCount'], { count: 1 });
      await expect(async () => {
        await toggle.focus();
        await page.keyboard.press('Space');
        await expect(dialog).toBeVisible();
        try {
          await expect(dialog).toContainText(body, { timeout: 1_000 });
        } catch (e) {
          await page.keyboard.press('Escape');
          throw e;
        }
      }).toPass({ timeout: 15_000 });

      await expect(dialog).toHaveAttribute('aria-modal', 'true');
      await expect(cancel).toBeFocused();
      expect(await axe(page), `axe (${locale}) on the confirm dialog`).toEqual([]);

      // Tab is trapped between the two buttons, both directions.
      await page.keyboard.press('Tab');
      await expect(accept).toBeFocused();
      await page.keyboard.press('Tab');
      await expect(cancel).toBeFocused();
      await page.keyboard.press('Shift+Tab');
      await expect(accept).toBeFocused();

      // Esc cancels: the flag stays on and focus returns to the toggle.
      await page.keyboard.press('Escape');
      await expect(dialog).toHaveCount(0);
      await expect(toggle).toBeChecked();
      await expect(toggle).toBeFocused();

      // The cancel button (Enter) keeps it as well.
      await page.keyboard.press('Space');
      await expect(dialog).toBeVisible();
      await expect(cancel).toBeFocused();
      await page.keyboard.press('Enter');
      await expect(dialog).toHaveCount(0);
      await expect(toggle).toBeChecked();
      await expect(toggle).toBeFocused();
      await expect(
        page.getByRole('status').filter({ hasText: T['archives.form.saved'] }),
      ).toHaveCount(0);

      // Confirm: Space, Tab to the accept button, Enter.
      await page.keyboard.press('Space');
      await expect(dialog).toBeVisible();
      await page.keyboard.press('Tab');
      await expect(accept).toBeFocused();
      await page.keyboard.press('Enter');
      await expect(dialog).toHaveCount(0);
      await expect(toggle).not.toBeChecked();

      // Save from the keyboard; the banner offers Scan now and Done.
      await page.getByLabel(T['admin.libraries.form.name'], { exact: true }).focus();
      await page.keyboard.press('Enter');
      const banner = page.getByRole('status').filter({ hasText: T['archives.form.saved'] });
      await expect(banner).toBeVisible();
      const scanNow = banner.getByRole('button', { name: T['archives.form.scanNow'] });
      const done = banner.getByRole('button', { name: T['archives.form.done'] });
      await expect(scanNow).toBeVisible();
      await expect(done).toBeVisible();
      expect(await axe(page), `axe (${locale}) on the saved banner`).toEqual([]);

      await scanNow.focus();
      await page.keyboard.press('Enter');
      await expect(banner).toContainText(T['archives.form.scanStarted']);

      // The flag is off from the next scan on: the zipped book leaves the list.
      await expectBook(page, false);

      await page.goto('/libraries');
      await card(page).getByRole('link', { name: NAME, exact: true }).click();
      await expect(
        page.getByRole('checkbox', { name: T['archives.form.toggle'] }),
      ).not.toBeChecked();
    });

    test('re-enabling needs no confirm and the book comes back after a scan', async ({ page }) => {
      test.setTimeout(120_000);
      await setLocale(page, locale);
      await page.goto('/libraries');
      await card(page).getByRole('link', { name: NAME, exact: true }).click();

      const toggle = page.getByRole('checkbox', { name: T['archives.form.toggle'] });
      await expect(toggle).not.toBeChecked();
      await toggle.focus();
      await page.keyboard.press('Space');
      await expect(toggle).toBeChecked();
      await expect(page.getByRole('dialog')).toHaveCount(0);

      await page.getByLabel(T['admin.libraries.form.name'], { exact: true }).focus();
      await page.keyboard.press('Enter');
      const banner = page.getByRole('status').filter({ hasText: T['archives.form.saved'] });
      await expect(banner).toBeVisible();
      await banner.getByRole('button', { name: T['archives.form.scanNow'] }).click();
      await expect(banner).toContainText(T['archives.form.scanStarted']);
      await banner.getByRole('button', { name: T['archives.form.done'] }).click();
      await expect(page).toHaveURL(/\/libraries$/);

      await expectBook(page, true);
    });
  });
}
