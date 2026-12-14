import AxeBuilder from '@axe-core/playwright';
import { mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

import { type Page, expect, test } from '@playwright/test';

import { BASE_URL, LIBRARY_ROOT, STORAGE_STATE } from './support/env';
import { garbageZip, minimalEpub, nestedZipEntry, zipDeflated } from './support/zip';

/**
 * Archive health on the library list (feature 005, US6; FR-048, NFR-015,
 * SC-011), in English and in German.
 *
 * Per locale, two libraries over their own folders:
 *   - "problems": a valid deflated ZIP holding a book and a nested ZIP (the
 *     nested one is skipped), plus a garbage ZIP (UNREADABLE / CORRUPT). The
 *     counts row, the status chip and the disclosure (keyboard-only) with the
 *     translated error code are asserted;
 *   - "clean": one valid ZIP and nothing wrong, whose disclosure shows the
 *     empty state.
 *
 * Everything is removed at the end: both libraries through the UI, the folders
 * from disk. Axe (WCAG 2 A/AA) runs on the list, collapsed and expanded.
 */
const LOCALES = join(__dirname, '..', 'src', 'app', 'core', 'i18n', 'locales');

type Catalog = Record<string, string>;
type Locale = 'en' | 'de';

function catalog(locale: Locale): Catalog {
  const out: Catalog = {};
  for (const name of ['app', 'admin', 'archives-form', 'archives-health']) {
    Object.assign(out, JSON.parse(readFileSync(join(LOCALES, locale, `${name}.json`), 'utf8')));
  }
  return out;
}

const CATALOG: Record<Locale, Catalog> = { en: catalog('en'), de: catalog('de') };

function fill(text: string, values: Record<string, string | number>): string {
  return text.replace(/\{(\w+)\}/g, (_, key: string) => String(values[key]));
}

async function axe(page: Page) {
  const results = await new AxeBuilder({ page })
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
  const PROBLEMS = { name: `Zip problems ${locale}`, folder: `archives-e2e/problems-${locale}` };
  const CLEAN = { name: `Zip clean ${locale}`, folder: `archives-e2e/clean-${locale}` };

  test.describe(`Archive health (${locale})`, () => {
    test.describe.configure({ mode: 'serial' });

    test.beforeAll(() => {
      mkdirSync(join(LIBRARY_ROOT, PROBLEMS.folder), { recursive: true });
      mkdirSync(join(LIBRARY_ROOT, CLEAN.folder), { recursive: true });

      writeFileSync(
        join(LIBRARY_ROOT, PROBLEMS.folder, 'good.zip'),
        zipDeflated([
          {
            name: `Health Tale ${locale}.epub`,
            body: minimalEpub(`Health Tale ${locale}`, 'A. Author'),
          },
          nestedZipEntry('extras/nested.zip'),
        ]),
      );
      writeFileSync(join(LIBRARY_ROOT, PROBLEMS.folder, 'broken.zip'), garbageZip());

      writeFileSync(
        join(LIBRARY_ROOT, CLEAN.folder, 'tidy.zip'),
        zipDeflated([
          {
            name: `Tidy Tale ${locale}.epub`,
            body: minimalEpub(`Tidy Tale ${locale}`, 'B. Author'),
          },
        ]),
      );
    });

    test.afterAll(async ({ browser }) => {
      // A fresh context is English, whatever locale the tests used.
      const context = await browser.newContext({ baseURL: BASE_URL, storageState: STORAGE_STATE });
      const page = await context.newPage();
      const en = CATALOG.en;
      try {
        for (const lib of [PROBLEMS, CLEAN]) {
          await page.goto('/libraries');
          const link = page.getByRole('link', { name: lib.name, exact: true });
          if ((await link.count()) === 0) continue;
          await link.click();
          await page.getByRole('button', { name: en['admin.libraries.form.delete'] }).click();
          await page
            .getByRole('button', { name: en['admin.libraries.form.delete.confirm'], exact: true })
            .click();
          await expect(page).toHaveURL(/\/libraries$/);
        }
      } finally {
        await context.close();
        rmSync(join(LIBRARY_ROOT, 'archives-e2e', `problems-${locale}`), {
          recursive: true,
          force: true,
        });
        rmSync(join(LIBRARY_ROOT, 'archives-e2e', `clean-${locale}`), {
          recursive: true,
          force: true,
        });
      }
    });

    function card(page: Page, name: string) {
      return page.locator('li.card').filter({ has: page.getByRole('heading', { name, level: 2 }) });
    }

    function region(page: Page, name: string) {
      return card(page, name).getByRole('region', { name: T['archives.health.title'] });
    }

    test('creates both libraries and scans them', async ({ page }) => {
      test.setTimeout(150_000);
      await setLocale(page, locale);

      for (const lib of [PROBLEMS, CLEAN]) {
        await page.goto('/libraries/new');
        await page.getByLabel(T['admin.libraries.form.name'], { exact: true }).fill(lib.name);
        await page.locator('.path-row input').fill(lib.folder);
        await expect(page.getByRole('checkbox', { name: T['archives.form.toggle'] })).toBeChecked();
        await page.keyboard.press('Enter');
        await expect(page).toHaveURL(/\/libraries$/);
        await expect(card(page, lib.name)).toBeVisible();
      }

      // The server runs one scan job at a time (a second "Scan now" while one is
      // queued or running answers 409), so the scans are sequential: PROBLEMS
      // first, and only once its counts have landed is CLEAN started. The
      // health row can land a moment before the job is marked finished, so the
      // CLEAN click is retried until its own counts show up (a 409 is harmless).
      await card(page, PROBLEMS.name)
        .getByRole('button', { name: T['admin.libraries.scanNow'] })
        .click();
      await expect(async () => {
        await page.goto('/libraries');
        await expect(
          region(page, PROBLEMS.name).getByText(
            fill(T['archives.health.count.archives'], { count: 2 }),
          ),
        ).toBeVisible({ timeout: 3_000 });
      }).toPass({ timeout: 60_000, intervals: [1_000, 2_000, 3_000] });

      await expect(async () => {
        await page.goto('/libraries');
        const clean = region(page, CLEAN.name).getByText(
          fill(T['archives.health.count.archives'], { count: 1 }),
        );
        if (!(await clean.isVisible())) {
          await card(page, CLEAN.name)
            .getByRole('button', { name: T['admin.libraries.scanNow'] })
            .click();
        }
        await expect(clean).toBeVisible({ timeout: 5_000 });
      }).toPass({ timeout: 60_000, intervals: [500, 1_000, 2_000] });

      // Health is pushed live; reload as a fallback until the counts settle.
      await expect(async () => {
        await page.goto('/libraries');
        await expect(
          region(page, PROBLEMS.name).getByText(
            fill(T['archives.health.count.archives'], { count: 2 }),
          ),
        ).toBeVisible({ timeout: 3_000 });
        await expect(
          region(page, CLEAN.name).getByText(
            fill(T['archives.health.count.archives'], { count: 1 }),
          ),
        ).toBeVisible({ timeout: 3_000 });
      }).toPass({ timeout: 90_000, intervals: [1_000, 2_000, 3_000] });
    });

    test('shows counts, a status chip and the problem list with a translated reason', async ({
      page,
    }) => {
      await setLocale(page, locale);
      await page.goto('/libraries');
      const section = region(page, PROBLEMS.name);
      await expect(section).toBeVisible();

      // Counts row: two archives, one unreadable, one skipped (nested) entry.
      await expect(
        section.getByText(fill(T['archives.health.count.archives'], { count: 2 })),
      ).toBeVisible();
      await expect(
        section.getByText(fill(T['archives.health.count.unreadable'], { count: 1 })),
      ).toBeVisible();
      await expect(
        section.getByText(fill(T['archives.health.count.skipped'], { count: 1 })),
      ).toBeVisible();
      await expect(
        section.getByText(fill(T['archives.health.count.encrypted'], { count: 0 })),
      ).toBeVisible();

      // Status chip: icon plus text, not colour alone.
      const chip = section.getByTestId('archives-problem-chip');
      await expect(chip).toContainText(fill(T['archives.health.chip.problems'], { count: 1 }));
      expect(await axe(page), `axe (${locale}) on the list, collapsed`).toEqual([]);

      // Disclosure, keyboard-only.
      const toggle = section.getByRole('button', { name: T['archives.health.disclosure.show'] });
      await expect(toggle).toHaveAttribute('aria-expanded', 'false');
      const panelId = await toggle.getAttribute('aria-controls');
      expect(panelId).toBeTruthy();
      await toggle.focus();
      await page.keyboard.press('Enter');

      const hide = section.getByRole('button', { name: T['archives.health.disclosure.hide'] });
      await expect(hide).toHaveAttribute('aria-expanded', 'true');
      await expect(hide).toBeFocused();

      const table = section.getByRole('table', { name: T['archives.health.table.caption'] });
      await expect(table).toBeVisible();
      for (const key of ['path', 'status', 'reason', 'skipped', 'encrypted']) {
        await expect(
          table.getByRole('columnheader', { name: T[`archives.health.table.${key}`], exact: true }),
        ).toBeVisible();
      }

      // The garbage zip: Unreadable, with the translated CORRUPT reason.
      const broken = table.getByRole('row').filter({ hasText: 'broken.zip' });
      await expect(broken).toHaveCount(1);
      await expect(broken).toContainText(T['archives.health.status.UNREADABLE']);
      await expect(broken).toContainText(T['archives.health.error.CORRUPT']);

      // The valid zip with the nested one: OK, no reason, one skipped entry.
      const good = table.getByRole('row').filter({ hasText: 'good.zip' });
      await expect(good).toHaveCount(1);
      await expect(good).toContainText(T['archives.health.status.OK']);
      await expect(good.getByLabel(T['archives.health.error.none'])).toBeVisible();
      await expect(good.getByRole('cell').nth(3)).toHaveText('1');

      expect(await axe(page), `axe (${locale}) on the list, expanded`).toEqual([]);

      // Space collapses again.
      await page.keyboard.press('Space');
      await expect(
        section.getByRole('button', { name: T['archives.health.disclosure.show'] }),
      ).toHaveAttribute('aria-expanded', 'false');
      await expect(table).toBeHidden();
    });

    test('a clean library shows its counts and the empty state', async ({ page }) => {
      await setLocale(page, locale);
      await page.goto('/libraries');
      const section = region(page, CLEAN.name);
      await expect(section).toBeVisible();

      await expect(
        section.getByText(fill(T['archives.health.count.archives'], { count: 1 })),
      ).toBeVisible();
      await expect(
        section.getByText(fill(T['archives.health.count.unreadable'], { count: 0 })),
      ).toBeVisible();
      await expect(
        section.getByText(fill(T['archives.health.count.skipped'], { count: 0 })),
      ).toBeVisible();
      await expect(section.getByTestId('archives-problem-chip')).toHaveCount(0);

      const toggle = section.getByRole('button', { name: T['archives.health.disclosure.show'] });
      await toggle.focus();
      await page.keyboard.press('Enter');
      await expect(section.getByText(T['archives.health.empty'], { exact: true })).toBeVisible();
      await expect(section.getByRole('table')).toHaveCount(0);
      expect(await axe(page), `axe (${locale}) on the clean library`).toEqual([]);
    });
  });
}
