import { expect, test } from '@playwright/test';

import { LIBRARY_ROOT } from './support/env';

const RENAMED = 'Reading Room';

test.describe('Server settings', () => {
  test('renames the server, and the change reaches every screen', async ({ page }) => {
    await page.goto('/settings');
    await expect(page.getByRole('heading', { name: 'Server settings' })).toBeVisible();

    await page.getByLabel('Name').fill(RENAMED);
    await page.getByRole('button', { name: 'Save changes' }).click();
    await expect(page.getByText('Saved')).toBeVisible();

    // The name is stored, not merely held in the form: the shell reads it back
    // from the public subset on a cold load.
    await page.reload();
    await expect(page.locator('.brand-name')).toHaveText(RENAMED);
  });

  test('the runtime block is a report, not a disabled form', async ({ page }) => {
    await page.goto('/settings');

    // §13.1, decision 4: a value that cannot be changed is presented as a fact,
    // never as a greyed-out input an administrator would try to edit.
    const runtime = page.locator('.card').filter({ hasText: 'Runtime facts' });
    await expect(runtime.locator('input')).toHaveCount(0);
    await expect(runtime.getByRole('row').filter({ hasText: 'Library root' })).toContainText(
      LIBRARY_ROOT,
    );
    await expect(runtime.getByRole('row').filter({ hasText: 'Safe mode' })).toContainText('Off');
  });

  test('refuses a page size outside the permitted range', async ({ page }) => {
    await page.goto('/settings');

    await page.getByLabel('Default page size').fill('9999');
    await expect(page.getByRole('button', { name: 'Save changes' })).toBeDisabled();

    await page.getByRole('button', { name: 'Revert' }).click();
    await expect(page.getByLabel('Default page size')).toHaveValue('20');
  });

  test('restores the name so later screens read as shipped', async ({ page }) => {
    await page.goto('/settings');

    await page.getByLabel('Name').fill('BookShop');
    await page.getByRole('button', { name: 'Save changes' }).click();
    await expect(page.getByText('Saved')).toBeVisible();
  });
});
