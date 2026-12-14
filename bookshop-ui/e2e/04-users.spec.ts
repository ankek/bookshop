import { expect, test } from '@playwright/test';

import { ADMIN, LIBRARY_NAME, READER } from './support/env';
import { EXPECTED_BOOK_COUNT } from './support/library';

const STRANGER = { username: 'stranger', password: 'no library at all' };

test.describe('Administration', () => {
  test('creates a reader with no capabilities and one library', async ({ page }) => {
    await page.goto('/users/new');

    await page.getByLabel('Username').fill(READER.username);
    await page.getByLabel('Password').fill(READER.password);
    await page.getByRole('checkbox', { name: LIBRARY_NAME }).check();
    await page.getByRole('button', { name: 'Create user' }).click();

    await expect(page).toHaveURL(/\/users$/);
    const row = page.getByRole('row').filter({ hasText: READER.username });
    await expect(row).toContainText(LIBRARY_NAME);
  });

  test('creates a second reader with no library at all', async ({ page }) => {
    await page.goto('/users/new');

    await page.getByLabel('Username').fill(STRANGER.username);
    await page.getByLabel('Password').fill(STRANGER.password);
    await page.getByRole('button', { name: 'Create user' }).click();

    await expect(page).toHaveURL(/\/users$/);
    await expect(page.getByRole('row').filter({ hasText: STRANGER.username })).toBeVisible();
  });

  test('refuses to demote the last administrator', async ({ page }) => {
    await page.goto('/users');
    await page.getByRole('link', { name: ADMIN.username, exact: true }).click();

    await page.getByRole('checkbox', { name: 'Administrator' }).uncheck();
    await page.getByRole('button', { name: 'Save changes' }).click();

    // An installation nobody can administer is not a state the API allows a
    // client to reach, and the screen reports the refusal as the server framed
    // it — code and all (§13.1, decision 3).
    const banner = page.getByRole('alert');
    await expect(banner).toContainText('The last administrator cannot be removed or demoted');
    await expect(banner).toContainText('VALIDATION_FAILED');
  });
});

/**
 * Everything below runs as a reader, in a context that carries none of the
 * administrator's session.
 */
test.describe('As a reader', () => {
  test.use({ storageState: { cookies: [], origins: [] } });

  test.beforeEach(async ({ page }) => {
    await page.goto('/login');
    await page.getByLabel('Username').fill(READER.username);
    await page.getByLabel('Password').fill(READER.password);
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page).toHaveURL(/\/books$/);
  });

  test('sees the books of the library they were assigned', async ({ page }) => {
    await expect(page.locator('.grid > li')).toHaveCount(EXPECTED_BOOK_COUNT);
    await expect(page.locator('.role')).toHaveText('Reader');
  });

  test('is not shown doors that will not open', async ({ page }) => {
    const rail = page.getByRole('navigation', { name: 'Main' });
    await expect(rail.getByRole('link', { name: 'Libraries' })).toHaveCount(0);
    await expect(rail.getByRole('link', { name: 'Users' })).toHaveCount(0);
    await expect(rail.getByRole('link', { name: 'Settings' })).toHaveCount(0);

    // The guard mirrors the server; it does not replace it (§13.1, decision 2).
    await page.goto('/libraries');
    await expect(page).toHaveURL(/\/books$/);
    await page.goto('/users');
    await expect(page).toHaveURL(/\/books$/);
  });

  test('cannot download without the capability', async ({ page }) => {
    await page.locator('.grid > li a').first().click();
    await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
    await expect(page.locator('aside').getByRole('button', { name: 'Download' })).toHaveCount(0);
  });
});

test.describe('As a reader with no library', () => {
  test.use({ storageState: { cookies: [], origins: [] } });

  test('sees an empty library rather than someone else’s', async ({ page }) => {
    await page.goto('/login');
    await page.getByLabel('Username').fill(STRANGER.username);
    await page.getByLabel('Password').fill(STRANGER.password);
    await page.getByRole('button', { name: 'Sign in' }).click();

    await expect(page).toHaveURL(/\/books$/);
    await expect(page.getByText('0 books', { exact: true })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'No books yet' })).toBeVisible();
  });
});
