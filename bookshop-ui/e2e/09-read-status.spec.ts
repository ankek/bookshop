import { type Page, expect, test } from '@playwright/test';

import { BASE_URL, READER } from './support/env';
import { BOOKS } from './support/library';

/**
 * Reading status: set it on a book, filter by it on /books, and prove it is
 * per user. The reader created by 04-users is assigned the e2e library, so no
 * extra assignment is needed here.
 *
 * Cleanup: both users' statuses for the book are reset to UNREAD at the end,
 * so the state later specs see is the one 08 left.
 */
const TITLE = BOOKS.dune.title;

test.describe.configure({ mode: 'serial' });

const control = (page: Page) => page.locator('app-read-status-control');
const radio = (page: Page, name: string) => control(page).getByRole('radio', { name, exact: true });
const chip = (page: Page, name: RegExp) =>
  page.getByRole('group', { name: 'Reading status' }).getByRole('button', { name });
const tile = (page: Page) => page.locator('.grid .title').filter({ hasText: /^Dune$/ });

async function openDetail(page: Page) {
  await page.goto('/books');
  await page
    .locator('.grid .title')
    .filter({ hasText: /^Dune$/ })
    .click();
  await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
  await expect(control(page)).toBeVisible();
}

async function setStatus(page: Page, label: string) {
  await radio(page, label).click();
  await expect(radio(page, label)).toHaveAttribute('aria-checked', 'true');
  await expect(page.getByTestId('read-status-live')).toHaveText(`Marked as ${label}`);
}

async function signInAsReader(browser: import('@playwright/test').Browser) {
  const context = await browser.newContext({
    baseURL: BASE_URL,
    storageState: { cookies: [], origins: [] },
  });
  const page = await context.newPage();
  await page.goto('/login');
  await page.getByLabel('Username').fill(READER.username);
  await page.getByLabel('Password').fill(READER.password);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page).toHaveURL(/\/books$/);
  return { context, page };
}

test.describe('Reading status', () => {
  test('the administrator marks a book as Reading and it persists', async ({ page }) => {
    await openDetail(page);
    await expect(radio(page, 'Unread')).toHaveAttribute('aria-checked', 'true');

    await setStatus(page, 'Reading');

    await page.reload();
    await expect(control(page)).toBeVisible();
    await expect(radio(page, 'Reading')).toHaveAttribute('aria-checked', 'true');
    await expect(radio(page, 'Unread')).toHaveAttribute('aria-checked', 'false');
  });

  test('the status filter lives in the URL and survives a reload', async ({ page }) => {
    await page.goto('/books');

    await chip(page, /Reading/).click();
    await expect(page).toHaveURL(/[?&]readStatus=READING(&|$)/);
    await expect(chip(page, /Reading/)).toHaveAttribute('aria-pressed', 'true');
    await expect(page.locator('.grid > li')).toHaveCount(1);
    await expect(tile(page)).toHaveCount(1);

    // Added out of order on purpose: the URL is canonical, UNREAD, READING, READ.
    await chip(page, /^(✓\s*)?Read$/).click();
    await expect(page).toHaveURL(/readStatus=READING&readStatus=READ(&|$)/);
    await expect(tile(page)).toHaveCount(1);

    await page.reload();
    await expect(page).toHaveURL(/readStatus=READING&readStatus=READ(&|$)/);
    await expect(chip(page, /Reading/)).toHaveAttribute('aria-pressed', 'true');
    await expect(chip(page, /^(✓\s*)?Read$/)).toHaveAttribute('aria-pressed', 'true');
    await expect(chip(page, /Unread/)).toHaveAttribute('aria-pressed', 'false');
    await expect(page.locator('.grid > li')).toHaveCount(1);
    await expect(tile(page)).toHaveCount(1);
  });

  test('statuses are per user', async ({ browser, page }) => {
    const { context, page: reader } = await signInAsReader(browser);
    try {
      await openDetail(reader);
      await expect(radio(reader, 'Unread')).toHaveAttribute('aria-checked', 'true');

      await reader.goto('/books?readStatus=READING');
      await expect(chip(reader, /Reading/)).toHaveAttribute('aria-pressed', 'true');
      await expect(reader.getByText('Nothing matches these filters')).toBeVisible();
      await expect(tile(reader)).toHaveCount(0);

      await openDetail(reader);
      await setStatus(reader, 'Read');
      await reader.reload();
      await expect(radio(reader, 'Read')).toHaveAttribute('aria-checked', 'true');
    } finally {
      await context.close();
    }

    // The reader's change did not touch the administrator's.
    await openDetail(page);
    await expect(radio(page, 'Reading')).toHaveAttribute('aria-checked', 'true');
    await expect(radio(page, 'Read')).toHaveAttribute('aria-checked', 'false');
  });

  test('resets both users to Unread', async ({ browser, page }) => {
    await openDetail(page);
    await setStatus(page, 'Unread');
    await page.reload();
    await expect(radio(page, 'Unread')).toHaveAttribute('aria-checked', 'true');

    const { context, page: reader } = await signInAsReader(browser);
    try {
      await openDetail(reader);
      await setStatus(reader, 'Unread');
    } finally {
      await context.close();
    }
  });
});
