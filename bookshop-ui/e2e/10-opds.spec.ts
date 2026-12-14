import { type APIRequestContext, type Page, expect, request, test } from '@playwright/test';

import { BASE_URL, READER } from './support/env';

/**
 * OPDS end to end: the catalog lives at `/opds/` and every signed-in user can
 * use it with their login username and password (HTTP Basic). The Account
 * screen shows the catalog URL, and an HTTP client standing in for an e-reader
 * browses the feed and downloads a book with the reader's login.
 *
 * Downloading a book still needs the Download capability, so the reader is
 * granted it up front. Cleanup takes it back, so the state later specs see is
 * the one 09 left.
 */
const OPDS_ROOT = '/opds/';
const ACQUISITION_REL = 'http://opds-spec.org/acquisition';

test.describe.configure({ mode: 'serial' });

async function setReaderDownload(page: Page, on: boolean) {
  await page.goto('/users');
  await page.getByRole('link', { name: READER.username, exact: true }).click();
  const box = page.getByRole('checkbox', { name: /^Download/i });
  if (on) await box.check();
  else await box.uncheck();
  await page.getByRole('button', { name: 'Save changes' }).click();
  await expect(page).toHaveURL(/\/users$/);
}

/** An HTTP client that sends Basic credentials with every request, like a reader app. */
function readerClient(password: string): Promise<APIRequestContext> {
  return request.newContext({
    baseURL: BASE_URL,
    httpCredentials: { username: READER.username, password, send: 'always' },
  });
}

test.describe('OPDS catalog', () => {
  test('an administrator grants the reader the Download capability', async ({ page }) => {
    await setReaderDownload(page, true);
  });

  test('the account page shows the catalog URL and a copy button', async ({ browser }) => {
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

    await page.goto('/account');
    await expect(page.getByRole('heading', { name: 'OPDS catalog' })).toBeVisible();
    const url = page.getByRole('textbox', { name: 'Catalog URL' });
    await expect(url).toHaveValue(/\/opds\/$/);
    await expect(url).toHaveAttribute('readonly', '');
    await expect(page.getByRole('button', { name: 'Copy catalog URL' })).toBeVisible();
    await expect(
      page.getByText('Use your BookShop username and password in your reader app.'),
    ).toBeVisible();

    await context.close();
  });

  test('the login credentials browse the catalog and download a book', async () => {
    const client = await readerClient(READER.password);

    const root = await client.get(OPDS_ROOT);
    expect(root.status()).toBe(200);
    expect(root.headers()['content-type']).toContain('application/atom+xml');
    expect(root.headers()['content-type']).toContain('kind=navigation');
    expect(await root.text()).toContain('<feed');

    const books = await client.get(`${OPDS_ROOT}books`);
    expect(books.status()).toBe(200);
    expect(books.headers()['content-type']).toContain('kind=acquisition');
    const feed = await books.text();

    const link = new RegExp(`<link\\b[^>]*>`, 'g');
    const acquisition = (feed.match(link) ?? []).find((tag) => tag.includes(ACQUISITION_REL));
    expect(acquisition, 'the feed carries an acquisition link').toBeDefined();
    const href = /href="([^"]+)"/.exec(acquisition ?? '')?.[1];
    expect(href).toMatch(/^\//);

    const download = await client.get((href ?? '').replace(/&amp;/g, '&'));
    expect(download.status()).toBe(200);
    expect((await download.body()).length).toBeGreaterThan(0);

    await client.dispose();
  });

  test('the wrong password is refused', async () => {
    const client = await readerClient('definitely not the password');
    expect((await client.get(OPDS_ROOT)).status()).toBe(401);
    await client.dispose();
  });

  test('cleanup: the reader loses the Download capability again', async ({ page }) => {
    await setReaderDownload(page, false);
  });
});
