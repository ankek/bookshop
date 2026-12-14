import AxeBuilder from '@axe-core/playwright';
import { expect, test } from '@playwright/test';

import { READER } from './support/env';

/**
 * The audit log screen (admin only): a failed login is listed, the filters
 * narrow the table, "Verify chain" runs to completion as a task, the screen
 * passes an axe WCAG 2.1 AA scan, and a reader is refused.
 *
 * Rate limiter: exactly one failed login is made (limit is 10/min per IP and
 * per username).
 */
const BAD_USERNAME = 'ghost-audit-probe';

test.describe.configure({ mode: 'serial' });

test.describe('Audit log as administrator', () => {
  test('a failed login appears in the list', async ({ page }) => {
    const res = await page.request.post('/api/v1/auth/login', {
      data: { username: BAD_USERNAME, password: 'definitely wrong' },
    });
    expect(res.status()).toBe(401);

    await page.goto('/audit');
    await expect(page.getByRole('heading', { name: 'Audit log', level: 1 })).toBeVisible();
    const row = page
      .getByRole('row')
      .filter({ hasText: 'Login failed' })
      .filter({ hasText: BAD_USERNAME });
    await expect(row).toHaveCount(1);
    await expect(row.getByRole('cell', { name: 'anonymous', exact: true })).toBeVisible();
    await expect(row).toContainText(`username: ${BAD_USERNAME}`);
  });

  test('filters by action and by actor', async ({ page }) => {
    await page.goto('/audit');
    const body = page.getByRole('table', { name: 'Audit entries' }).locator('tbody tr');
    await expect(body.first()).toBeVisible();

    // By action: every remaining row is a failed login, ours among them.
    await page.getByRole('checkbox', { name: 'Login failed', exact: true }).check();
    await page.getByRole('button', { name: 'Apply filters' }).click();
    await expect(body.filter({ hasText: BAD_USERNAME })).toHaveCount(1);
    await expect(body.filter({ hasNotText: 'Login failed' })).toHaveCount(0);

    // By actor: the failed login is anonymous; admin has none under that action.
    await page.getByLabel('Actor').fill('admin');
    await page.getByRole('button', { name: 'Apply filters' }).click();
    await expect(page.getByText('No audit entries match.')).toBeVisible();

    await page.getByLabel('Actor').fill('anonymous');
    await page.getByRole('button', { name: 'Apply filters' }).click();
    await expect(body.filter({ hasText: BAD_USERNAME })).toHaveCount(1);

    // Reset restores the unfiltered list (other actions return).
    await page.getByRole('button', { name: 'Reset' }).click();
    await expect(body.filter({ hasNotText: 'Login failed' }).first()).toBeVisible();
  });

  test('Verify chain starts a task that completes', async ({ page }) => {
    test.setTimeout(90_000);
    await page.goto('/audit');
    await page.getByRole('button', { name: 'Verify chain' }).click();
    await expect(page.getByText('Verification started.')).toBeVisible();

    await page.getByRole('link', { name: 'View task' }).click();
    await expect(page).toHaveURL(/\/tasks$/);
    const row = page.getByRole('row').filter({ hasText: 'Audit verify' }).first();
    await expect(row).toBeVisible();
    await expect(row.locator('.status')).toHaveText('completed', { timeout: 60_000 });
  });

  test('passes an axe WCAG 2.1 AA scan', async ({ page }) => {
    await page.goto('/audit');
    await expect(page.getByRole('table', { name: 'Audit entries' })).toBeVisible();

    const results = await new AxeBuilder({ page })
      .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
      .analyze();
    expect(results.violations).toEqual([]);
  });
});

test.describe('Audit log as a reader', () => {
  test.use({ storageState: { cookies: [], origins: [] } });

  test('cannot open the screen and the API answers 403', async ({ page }) => {
    await page.goto('/login');
    await page.getByLabel('Username').fill(READER.username);
    await page.getByLabel('Password').fill(READER.password);
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page).toHaveURL(/\/books$/);

    const rail = page.getByRole('navigation', { name: 'Main' });
    await expect(rail.getByRole('link', { name: 'Audit log' })).toHaveCount(0);

    await page.goto('/audit');
    await expect(page).toHaveURL(/\/books$/);

    const login = await page.request.post('/api/v1/auth/login', {
      data: { username: READER.username, password: READER.password },
    });
    const { accessToken } = (await login.json()) as { accessToken: string };
    const res = await page.request.get('/api/v1/audit-logs', {
      headers: { Authorization: `Bearer ${accessToken}` },
    });
    expect(res.status()).toBe(403);
  });
});
