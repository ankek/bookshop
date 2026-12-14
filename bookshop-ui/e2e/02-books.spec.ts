import { type Page, expect, test } from '@playwright/test';

import { BOOKS, EXPECTED_BOOK_COUNT } from './support/library';

/**
 * The list layout gives every title a link of its own, so "Dune" can be
 * distinguished from "Dune Messiah". In the grid a tile's accessible name also
 * carries the cover and the author, which makes exact matching impossible.
 */
async function asList(page: Page) {
  await page.getByRole('button', { name: 'List', exact: true }).click();
  return page.locator('.link-title');
}

test.describe('Books', () => {
  test('lists what the scan produced', async ({ page }) => {
    await page.goto('/books');

    await expect(page.getByRole('heading', { name: 'All books' })).toBeVisible();
    await expect(page.getByText(`${EXPECTED_BOOK_COUNT} books`, { exact: true })).toBeVisible();
    await expect(page.locator('.grid > li')).toHaveCount(EXPECTED_BOOK_COUNT);

    // Default sort is title ascending; the collation of the server decides
    // where "DRM ..." falls, so the exact set is asserted, not the order of
    // the formats added later.
    const titles = await (await asList(page)).allTextContents();
    expect(titles.map((t) => t.trim()).sort()).toEqual(
      [
        BOOKS.dune.title,
        BOOKS.messiah.title,
        BOOKS.sandman.title,
        BOOKS.fb2.title,
        BOOKS.mobi.title,
        BOOKS.cb7.title,
        BOOKS.drm.title,
      ].sort(),
    );
  });

  test('shows one work in two formats as one book', async ({ page }) => {
    await page.goto('/books');
    await (await asList(page)).filter({ hasText: /^Dune$/ }).click();

    await expect(page.getByRole('heading', { name: BOOKS.dune.title, level: 1 })).toBeVisible();
    await expect(page.getByText(BOOKS.dune.subtitle)).toBeVisible();
    await expect(page.getByText(BOOKS.dune.description)).toBeVisible();
    await expect(page.getByRole('link', { name: BOOKS.dune.author })).toBeVisible();
    await expect(page.getByRole('link', { name: `${BOOKS.dune.series} #1` })).toBeVisible();
    // The detail page shows the publisher in its "Published <date> by <publisher>" line.
    await expect(page.getByText(`by ${BOOKS.dune.publisher}`)).toBeVisible();

    // Dune.epub and dune.pdf differ only in case and extension, and are one
    // book with two files. Losing that rule would show up here as duplicates.
    const files = page.locator('table:has(thead) tbody tr');
    await expect(files).toHaveCount(2);
    await expect(files.filter({ hasText: 'Dune.epub' })).toContainText('primary');
    await expect(files.filter({ hasText: 'dune.pdf' })).toHaveCount(1);
  });

  for (const key of ['fb2', 'mobi', 'cb7', 'drm'] as const) {
    const book = BOOKS[key];

    test(`shows the ${key} book with its metadata${book.hasCover ? ' and cover' : ''}`, async ({
      page,
    }) => {
      await page.goto('/books');
      const links = await asList(page);
      await expect(links.filter({ hasText: new RegExp(`^${book.title}$`) })).toHaveCount(1);
      await links.filter({ hasText: new RegExp(`^${book.title}$`) }).click();

      await expect(page.getByRole('heading', { name: book.title, level: 1 })).toBeVisible();
      await expect(page.getByText(book.author).first()).toBeVisible();

      const cover = page.locator('aside app-book-cover img');
      if (book.hasCover) {
        await expect(cover).toBeVisible();
        await expect
          .poll(async () =>
            cover.evaluate((img: HTMLImageElement) => img.complete && img.naturalWidth > 0),
          )
          .toBe(true);
        expect(await cover.getAttribute('src')).toBeTruthy();
      } else {
        await expect(cover).toHaveCount(0);
        await expect(page.locator('aside app-book-cover .fallback')).toBeVisible();
      }

      // Only the DRM-protected file carries the badge.
      await expect(page.getByTestId('drm-badge')).toHaveCount(key === 'drm' ? 1 : 0);
    });
  }

  test('downloads a DRM-protected file unchanged (HTTP 200)', async ({ page }) => {
    await page.goto('/books');
    await (await asList(page)).filter({ hasText: new RegExp(`^${BOOKS.drm.title}$`) }).click();
    await expect(page.getByTestId('drm-badge')).toBeVisible();

    const response = page.waitForResponse((r) =>
      /\/api\/v1\/books\/\d+\/(files\/\d+\/)?download/.test(r.url()),
    );
    const download = page.waitForEvent('download');
    await page.locator('aside').getByRole('button', { name: 'Download' }).click();

    expect((await response).status()).toBe(200);
    expect((await download).suggestedFilename()).toBe(BOOKS.drm.file);
  });

  test('downloads the primary file', async ({ page }) => {
    await page.goto('/books');
    await (await asList(page)).filter({ hasText: /^Dune$/ }).click();

    const download = page.waitForEvent('download');
    await page.locator('aside').getByRole('button', { name: 'Download' }).click();

    // The format priority makes the EPUB primary, so the book-level download
    // serves it rather than the PDF sitting beside it.
    expect((await download).suggestedFilename()).toBe('Dune.epub');
  });

  test('filters by format through the URL alone', async ({ page }) => {
    await page.goto('/books?format=CBX');

    // Sandman's CBZ and the CB7 added for format coverage are both CBX.
    await expect(page.getByText('2 books', { exact: true })).toBeVisible();
    await expect(page.locator('.grid .title')).toHaveText(
      [BOOKS.sandman.title, BOOKS.cb7.title].sort(),
    );
    await expect(page.getByRole('button', { name: 'Clear filters' })).toBeVisible();
  });

  test('sorts through the URL, and degrades an unknown sort field', async ({ page }) => {
    await page.goto('/books?sort=title,desc');
    await expect(page.locator('.grid .title').first()).toHaveText(BOOKS.cb7.title);

    // A hand-edited URL must not produce 400 INVALID_SORT_FIELD on a screen
    // the reader did not ask to break (§13.1, decision 1).
    await page.goto('/books?sort=nonsense,asc');
    await expect(page.locator('.grid .title').first()).toHaveText(BOOKS.drm.title);
    await expect(page.locator('.banner-error')).toHaveCount(0);
  });

  test('finds a book by full-text search', async ({ page }) => {
    await page.goto('/books');

    const search = page.getByRole('searchbox', { name: 'Search the library' });
    await search.fill('arrakis');
    await search.press('Enter');

    await expect(page).toHaveURL(/search=arrakis/);
    await expect(page.locator('.grid .title')).toHaveText([BOOKS.dune.title]);
  });

  test('groups the catalog by author and by series', async ({ page }) => {
    await page.goto('/authors');
    await expect(page.getByText(BOOKS.dune.author)).toBeVisible();

    await page.goto('/series');
    await expect(page.getByText(BOOKS.dune.series)).toBeVisible();
    await expect(page.getByText(BOOKS.sandman.series)).toBeVisible();
  });
});
