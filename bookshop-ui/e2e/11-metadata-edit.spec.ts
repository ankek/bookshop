import AxeBuilder from '@axe-core/playwright';
import { type Locator, type Page, expect, test } from '@playwright/test';

import { chooseManage, manageButton } from './support/manage-menu';
import { BOOKS } from './support/library';

/**
 * Metadata edit mode (feature 004, US1): edit two fields and lock a third,
 * save, reload and see provenance "Edited" (MANUAL) and the locks; a
 * validation error shows inline; the whole flow works from the keyboard; axe
 * finds nothing serious.
 *
 * Works on "Dune Messiah", which no other spec asserts metadata on. The last
 * test puts values back and unlocks every group, so only provenance (which
 * has no UI to reset) differs from the scan state. This spec runs last (11).
 */
const TITLE = BOOKS.messiah.title;
const SUBTITLE = 'Edited by the e2e suite';
const PUBLISHER = 'E2E Press';

test.describe.configure({ mode: 'serial' });

const group = (page: Page, name: string): Locator => page.locator(`.group[data-group="${name}"]`);
const lock = (page: Page, label: string): Locator =>
  page.getByRole('button', { name: `Lock ${label}`, exact: true });
const field = (page: Page, label: string): Locator => page.getByLabel(label, { exact: true });

async function openDetail(page: Page) {
  await page.goto('/books');
  await page
    .locator('.grid .title')
    .filter({ hasText: new RegExp(`^${TITLE}$`) })
    .click();
  await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
}

async function openEditor(page: Page) {
  await openDetail(page);
  await chooseManage(page, 'edit-metadata');
  await expect(page.getByRole('group', { name: 'Edit metadata' })).toBeVisible();
}

test.describe('Metadata edit mode', () => {
  test('edits two fields, locks only a third, and both survive a reload', async ({ page }) => {
    await openEditor(page);

    await field(page, 'Subtitle').fill(SUBTITLE);
    await field(page, 'Publisher').fill(PUBLISHER);
    // Locks the language only; its value is untouched.
    await lock(page, 'Language').click();
    await expect(lock(page, 'Language')).toHaveAttribute('aria-pressed', 'true');

    await page.getByTestId('edit-save').click();
    await expect(page.getByRole('status').filter({ hasText: 'Metadata saved' })).toBeAttached();
    await expect(page.getByTestId('edit-save')).toHaveCount(0);
    await expect(page.getByText(SUBTITLE)).toBeVisible();

    await page.reload();
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
    await expect(page.getByText(SUBTITLE)).toBeVisible();
    await expect(page.getByText(PUBLISHER).first()).toBeVisible();

    await chooseManage(page, 'edit-metadata');
    await expect(field(page, 'Subtitle')).toHaveValue(SUBTITLE);
    await expect(field(page, 'Publisher')).toHaveValue(PUBLISHER);

    // Edited groups are Manual and locked by the save; the language is locked
    // without having been edited; an untouched group stays unlocked.
    for (const [name, label] of [
      ['subtitle', 'Subtitle'],
      ['publisher', 'Publisher'],
    ]) {
      await expect(group(page, name).locator('app-provenance-badge')).toContainText('Edited');
      await expect(lock(page, label)).toHaveAttribute('aria-pressed', 'true');
    }
    await expect(lock(page, 'Language')).toHaveAttribute('aria-pressed', 'true');
    await expect(group(page, 'language').locator('app-provenance-badge')).not.toContainText(
      'Edited',
    );
    await expect(lock(page, 'Tags')).toHaveAttribute('aria-pressed', 'false');
    await expect(group(page, 'tags').locator('app-provenance-badge')).not.toContainText('Edited');
  });

  test('a validation error is shown inline and nothing is saved', async ({ page }) => {
    await openEditor(page);

    await field(page, 'Title').fill('');
    await page.getByTestId('edit-save').click();

    const title = field(page, 'Title');
    await expect(group(page, 'title').getByText('Title is required.')).toBeVisible();
    await expect(title).toHaveAttribute('aria-invalid', 'true');
    await expect(title).toBeFocused();
    await expect(page.getByTestId('edit-summary')).toBeVisible();

    // Esc asks before discarding, and discarding leaves the stored title alone.
    await page.keyboard.press('Escape');
    await page.getByTestId('discard-confirm').click();
    await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
  });

  test('can be driven from the keyboard alone', async ({ page }) => {
    await openDetail(page);

    await manageButton(page).focus();
    await page.keyboard.press('Enter');
    // The menu opens on its first item, Edit.
    await expect(page.getByTestId('edit-metadata')).toBeFocused();
    await page.keyboard.press('Enter');
    // Focus lands on the first field.
    await expect(field(page, 'Title')).toBeFocused();

    // Title -> its lock toggle -> Subtitle.
    await page.keyboard.press('Tab');
    await expect(lock(page, 'Title')).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(field(page, 'Subtitle')).toBeFocused();
    await page.keyboard.press('Control+A');
    await page.keyboard.type('Typed without a mouse');

    // Esc with unsaved changes asks first; Enter on the focused "keep editing" keeps the draft.
    await page.keyboard.press('Escape');
    await expect(page.getByRole('alertdialog')).toBeVisible();
    await expect(page.getByTestId('discard-keep')).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(page.getByRole('alertdialog')).toHaveCount(0);
    await expect(field(page, 'Subtitle')).toHaveValue('Typed without a mouse');

    // Ctrl+Enter saves from anywhere in the form.
    await page.getByTestId('edit-cancel').focus();
    await page.keyboard.press('Control+Enter');
    await expect(page.getByTestId('edit-save')).toHaveCount(0);
    await expect(page.getByText('Typed without a mouse')).toBeVisible();
    // Focus returns to the Manage button (the Edit item is gone with the menu).
    await expect(manageButton(page)).toBeFocused();
  });

  test('passes an axe scan in edit mode with no serious violations', async ({ page }) => {
    await openEditor(page);
    await lock(page, 'Language').waitFor();

    const results = await new AxeBuilder({ page })
      .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
      .analyze();
    const serious = results.violations.filter(
      (v) => v.impact === 'serious' || v.impact === 'critical',
    );
    expect(serious).toEqual([]);
  });

  test('restores the values and unlocks every group', async ({ page }) => {
    await openEditor(page);

    await field(page, 'Subtitle').fill('');
    await field(page, 'Publisher').fill('');
    for (const label of ['Subtitle', 'Publisher', 'Language']) {
      const toggle = lock(page, label);
      if ((await toggle.getAttribute('aria-pressed')) === 'true') await toggle.click();
    }
    await page.getByTestId('edit-save').click();
    await expect(page.getByTestId('edit-save')).toHaveCount(0);

    await page.reload();
    await chooseManage(page, 'edit-metadata');
    await expect(field(page, 'Subtitle')).toHaveValue('');
    for (const label of ['Subtitle', 'Publisher', 'Language']) {
      await expect(lock(page, label)).toHaveAttribute('aria-pressed', 'false');
    }
  });
});
