import AxeBuilder from '@axe-core/playwright';
import { type Page, expect, test } from '@playwright/test';
import { deflateSync } from 'node:zlib';

import { BOOKS } from './support/library';
import { chooseManage, manageButton } from './support/manage-menu';

/**
 * Cover actions (feature 004, US2): upload a valid PNG (cover changes and the
 * book is locked, provenance MANUAL), upload a text file (error state), From
 * URL with a loopback address shows the forbidden state (A50), Generate asks
 * for confirmation and then replaces the cover (A66: the server has no preview
 * endpoint, so there is no preview step), axe finds nothing serious, and the
 * whole dialog works from the keyboard.
 *
 * Works on "Test Book Two" (MOBI, no embedded cover). 02-books asserts that
 * book's cover fallback, so this spec has to run after it; it is numbered 12
 * and the suite runs files in order on one worker. The uploaded cover stays.
 *
 * The UI has no cover lock or provenance badge, so "locked" and "Manual" are
 * asserted on the book payload the detail page fetches after a reload.
 */
const TITLE = BOOKS.mobi.title;

test.describe.configure({ mode: 'serial' });

/** A valid 8x12 solid PNG, built in memory so no binary fixture is committed. */
function tinyPng(): Buffer {
  const crcTable = Array.from({ length: 256 }, (_, n) => {
    let c = n;
    for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
    return c >>> 0;
  });
  const crc = (buf: Buffer): number => {
    let c = 0xffffffff;
    for (const byte of buf) c = crcTable[(c ^ byte) & 0xff] ^ (c >>> 8);
    return (c ^ 0xffffffff) >>> 0;
  };
  const chunk = (type: string, data: Buffer): Buffer => {
    const body = Buffer.concat([Buffer.from(type, 'ascii'), data]);
    const out = Buffer.alloc(body.length + 8);
    out.writeUInt32BE(data.length, 0);
    body.copy(out, 4);
    out.writeUInt32BE(crc(body), body.length + 4);
    return out;
  };
  const width = 8;
  const height = 12;
  const header = Buffer.alloc(13);
  header.writeUInt32BE(width, 0);
  header.writeUInt32BE(height, 4);
  header[8] = 8; // bit depth
  header[9] = 2; // RGB
  const row = Buffer.concat([Buffer.from([0]), Buffer.alloc(width * 3, 0x9b)]);
  const raw = Buffer.concat(Array.from({ length: height }, () => row));
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk('IHDR', header),
    chunk('IDAT', deflateSync(raw)),
    chunk('IEND', Buffer.alloc(0)),
  ]);
}

async function openDetail(page: Page) {
  await page.goto('/books');
  await page
    .locator('.grid .title')
    .filter({ hasText: new RegExp(`^${TITLE}$`) })
    .click();
  await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
}

async function openDialog(page: Page) {
  await openDetail(page);
  await chooseManage(page, 'cover-open');
  await expect(page.getByTestId('cover-dialog')).toBeVisible();
}

const coverImage = (page: Page) => page.locator('aside app-book-cover img');

async function expectCoverLoaded(page: Page) {
  await expect(coverImage(page)).toBeVisible();
  await expect
    .poll(() =>
      coverImage(page).evaluate((img: HTMLImageElement) => img.complete && img.naturalWidth > 0),
    )
    .toBe(true);
}

test.describe('Cover actions', () => {
  test('starts without a cover', async ({ page }) => {
    await openDetail(page);
    await expect(coverImage(page)).toHaveCount(0);
    await expect(page.locator('aside app-book-cover .fallback')).toBeVisible();
  });

  test('rejects a text file with an inline error and changes nothing', async ({ page }) => {
    await openDialog(page);

    await page.getByTestId('cover-file').setInputFiles({
      name: 'notes.txt',
      mimeType: 'text/plain',
      buffer: Buffer.from('not an image'),
    });

    await expect(page.getByTestId('cover-error-upload')).toBeVisible();
    await expect(page.getByTestId('cover-error-upload')).toContainText(
      'Only JPEG, PNG or WebP images can be used.',
    );
    await expect(page.getByTestId('cover-upload-use')).toHaveCount(0);

    await page.getByTestId('cover-close').click();
    await expect(page.getByTestId('cover-dialog')).toHaveCount(0);
    await expect(coverImage(page)).toHaveCount(0);
  });

  test('shows the forbidden state for a loopback address (A50)', async ({ page }) => {
    await openDialog(page);

    await page.getByTestId('cover-tab-url').click();
    await page.getByTestId('cover-url').fill('http://127.0.0.1:9/x.jpg');
    await page.getByTestId('cover-url-fetch').click();

    await expect(page.getByTestId('cover-error-url')).toContainText(
      'That address is not allowed. Use a public http or https image link.',
    );
    await expect(page.getByTestId('cover-url')).toHaveAttribute('aria-invalid', 'true');
    // The dialog stays open and nothing changed.
    await expect(page.getByTestId('cover-dialog')).toBeVisible();
    await page.getByTestId('cover-close').click();
    await expect(coverImage(page)).toHaveCount(0);
  });

  test('uploads a valid PNG: cover changes, locked, provenance MANUAL', async ({ page }) => {
    await openDialog(page);

    await page.getByTestId('cover-file').setInputFiles({
      name: 'cover.png',
      mimeType: 'image/png',
      buffer: tinyPng(),
    });
    // Preview before committing.
    await expect(page.getByRole('img', { name: 'Preview of the new cover' })).toBeVisible();
    await page.getByTestId('cover-upload-use').click();

    await expect(page.getByTestId('cover-dialog')).toHaveCount(0);
    await expect(page.getByRole('status').filter({ hasText: 'Cover updated' })).toBeAttached();
    await expectCoverLoaded(page);
    await expect(manageButton(page)).toBeFocused();

    // Locked and MANUAL, as the server stored it.
    const bookResponse = page.waitForResponse(
      (r) =>
        /\/api\/v1\/books\/\d+$/.test(new URL(r.url()).pathname) && r.request().method() === 'GET',
    );
    await page.reload();
    const body = await (await bookResponse).json();
    expect(body.metadata.coverLocked).toBe(true);
    expect(body.metadata.fieldSources.cover).toBe('MANUAL');
    await expectCoverLoaded(page);
  });

  test('Generate asks for confirmation, then replaces the cover (A66)', async ({ page }) => {
    await openDialog(page);

    await page.getByTestId('cover-tab-generate').click();
    await expect(page.getByText('This replaces the current cover.')).toBeVisible();
    // Nothing happens until the confirm button is pressed.
    await expect(page.getByTestId('cover-dialog')).toBeVisible();
    await page.getByTestId('cover-generate-use').click();

    await expect(page.getByTestId('cover-dialog')).toHaveCount(0);
    await expect(page.getByRole('status').filter({ hasText: 'Cover updated' })).toBeAttached();
    await expectCoverLoaded(page);
  });

  test('can be driven from the keyboard alone', async ({ page }) => {
    await openDetail(page);

    await manageButton(page).focus();
    await page.keyboard.press('Enter');
    // The menu opens on Edit; ArrowDown moves to Change cover.
    await page.keyboard.press('ArrowDown');
    await expect(page.getByTestId('cover-open')).toBeFocused();
    await page.keyboard.press('Enter');
    // Focus lands on the selected tab.
    await expect(page.getByTestId('cover-tab-upload')).toBeFocused();

    // Arrow keys move between the tabs; End goes to the last one.
    await page.keyboard.press('ArrowRight');
    await expect(page.getByTestId('cover-tab-url')).toBeFocused();
    await expect(page.getByTestId('cover-tab-url')).toHaveAttribute('aria-selected', 'true');
    await page.keyboard.press('End');
    await expect(page.getByTestId('cover-tab-generate')).toBeFocused();

    // Tab reaches the confirm button, Tab again the Close button, and the next
    // Tab wraps back inside the dialog (focus trap).
    await page.keyboard.press('Tab');
    await expect(page.getByTestId('cover-generate-use')).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(page.getByTestId('cover-close')).toBeFocused();
    await page.keyboard.press('Tab');
    await expect(page.getByTestId('cover-tab-generate')).toBeFocused();

    // Enter on the focused confirm button commits; focus returns to the trigger.
    await page.keyboard.press('Tab');
    await expect(page.getByTestId('cover-generate-use')).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('cover-dialog')).toHaveCount(0);
    await expect(manageButton(page)).toBeFocused();

    // Escape closes without changing anything.
    await page.keyboard.press('Enter');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('cover-dialog')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('cover-dialog')).toHaveCount(0);
    await expect(manageButton(page)).toBeFocused();
  });

  test('passes an axe scan with the dialog open and an error showing', async ({ page }) => {
    await openDialog(page);
    await page.getByTestId('cover-tab-url').click();
    await page.getByTestId('cover-url').fill('http://127.0.0.1:9/x.jpg');
    await page.getByTestId('cover-url-fetch').click();
    await expect(page.getByTestId('cover-error-url')).toBeVisible();

    const results = await new AxeBuilder({ page })
      .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
      .analyze();
    const serious = results.violations.filter(
      (v) => v.impact === 'serious' || v.impact === 'critical',
    );
    expect(serious).toEqual([]);
  });
});
