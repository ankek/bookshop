import AxeBuilder from '@axe-core/playwright';
import { type Locator, type Page, expect, test } from '@playwright/test';

import { ADMIN, LIBRARY_NAME, LIBRARY_ROOT } from './support/env';
import { EXPECTED_BOOK_COUNT, EXPECTED_FILE_COUNT, writeExtraEpub } from './support/library';

/**
 * Metadata refresh and review (feature 004, US4): a "Fill gaps" refresh with
 * review on runs over the fixture library against the provider stub (research
 * R-17), announces its progress, and leaves a proposal per book. The review
 * screen then approves one field, rejects one book, reports a proposal whose
 * field was edited meanwhile as skipped, and "Approve all >= 80" applies only
 * the high-scoring ones. The OVERWRITE confirmation, the keyboard shortcuts
 * and an axe scan are covered too.
 *
 * The stub answers every Open Library title search with all docs of
 * provider-fixtures/openlibrary/search.json, and a book takes the closest one,
 * so its match score depends on how near its title and author are. Two books
 * are dropped in next to the fixture library, each with a doc of its own that
 * carries a subtitle and a page count the book lacks:
 *   "Moonlit Harbor"  (doc "Moonlit Harbor")        -> Match 100%
 *   "Quiet Orchard"   (doc "Quiet Orchard Lane")    -> Match 83%
 * The fixture library's own books score below 80 ("Test Comic One", whose
 * stored provider id is fetched directly, scores 100). Runs last (14).
 *
 * State left behind: the two dropped files and their books; proposals this
 * spec did not consume (all scoring below 80) remain pending; "Moonlit Harbor"
 * and "Test Comic One" have provider values applied (bulk), "Quiet Orchard" has
 * its page count edited by hand (unlocked) and its subtitle applied, "Test Book
 * Two" has its proposal applied, "Preludes and Nocturnes" has none (rejected).
 */
const TONE = 'Moonlit Harbor';
const TWO = 'Quiet Orchard';
const REJECTED = 'Preludes and Nocturnes';
const SINGLE = 'Test Book Two';
const EDITED_PAGES = 123;

test.describe.configure({ mode: 'serial' });

const list = (page: Page): Locator => page.getByTestId('review-list').locator('> li');
const rowOf = (page: Page, title: string): Locator =>
  list(page).filter({ has: page.locator('a.title', { hasText: new RegExp(`^${title}$`) }) });

async function scores(page: Page): Promise<number[]> {
  const texts = await list(page).getByTestId('row-score').allTextContents();
  return texts.map((t) => Number(/(\d+)%/.exec(t)?.[1]));
}

async function token(page: Page): Promise<string> {
  return page.evaluate(
    async ({ u, p }) => {
      const r = await fetch('/api/v1/auth/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username: u, password: p }),
      });
      return ((await r.json()) as { accessToken: string }).accessToken;
    },
    { u: ADMIN.username, p: ADMIN.password },
  );
}

/** Runs `trigger` and waits for the proposals list request it causes. */
async function afterList(page: Page, trigger: () => Promise<void>) {
  const done = page.waitForResponse(
    (r) => r.url().includes('/metadata/proposals?') && r.request().method() === 'GET',
  );
  await trigger();
  await done;
}

async function openReview(page: Page) {
  await page.goto('/metadata/review');
  await expect(page.getByRole('heading', { name: 'Review metadata proposals' })).toBeVisible();
  await expect(list(page).first()).toBeVisible();
}

async function openRefreshDialog(page: Page) {
  await page.goto('/libraries');
  const card = page.locator('li', { has: page.getByRole('heading', { name: LIBRARY_NAME }) });
  await card.getByTestId('refresh-open').click();
  await expect(page.getByTestId('refresh-dialog')).toBeVisible();
}

test.describe('Metadata refresh and review', () => {
  test('drops two books that match the stub closely and scans them in', async ({ page }) => {
    writeExtraEpub(LIBRARY_ROOT, 'review-drop/Moonlit Harbor.epub', TONE);
    writeExtraEpub(LIBRARY_ROOT, 'review-drop/Quiet Orchard.epub', TWO);

    await page.goto('/libraries');
    await page.getByRole('button', { name: 'Scan now' }).click();
    await expect(page.getByText(`Scanned ${EXPECTED_FILE_COUNT + 2} files`)).toBeVisible({
      timeout: 60_000,
    });
    await expect(
      page.getByText(`Books: ${EXPECTED_BOOK_COUNT + 2}`, { exact: true }),
    ).toBeVisible();
  });

  test('Fill gaps with review on announces progress and ends with proposals', async ({ page }) => {
    await openRefreshDialog(page);

    // Defaults for Fill gaps: review is off until the user chooses it.
    await expect(page.getByTestId('mode-FILL_GAPS')).toBeChecked();
    await expect(page.getByTestId('refresh-review')).not.toBeChecked();
    await page.getByTestId('refresh-review').check();
    await page.getByTestId('refresh-start').click();

    const live = page.getByTestId('refresh-live');
    await expect(live).toContainText(
      /The refresh is running\.|books processed|The refresh finished\./,
    );
    await expect(live).toContainText('The refresh finished.', { timeout: 60_000 });
    await expect(page.getByTestId('refresh-progress')).toContainText('Finished');

    // Proposals, not writes: nothing was applied, and the books with gaps are proposed.
    const proposed = page.getByTestId('outcome-PROPOSED');
    await expect(proposed).toBeVisible();
    const count = Number(await proposed.locator('strong').textContent());
    expect(count).toBeGreaterThanOrEqual(4);
    await expect(page.getByTestId('outcome-APPLIED')).toHaveCount(0);

    // The dialog links to the proposals of this run.
    await page.getByTestId('refresh-review-link').click();
    await expect(page).toHaveURL(/\/metadata\/review\?taskId=/);
    await expect(page.getByTestId('filter-run')).toBeVisible();
    await expect(list(page).first()).toBeVisible();
    expect(await list(page).count()).toBe(count);
  });

  test('lists proposals by match score, high and low', async ({ page }) => {
    await openReview(page);

    const all = await scores(page);
    expect(all).toEqual([...all].sort((a, b) => b - a));
    expect(all.some((s) => s >= 80)).toBe(true);
    expect(all.some((s) => s < 80)).toBe(true);

    await expect(rowOf(page, TONE).getByTestId('row-score')).toHaveText('Match 100%');
    await expect(rowOf(page, TWO).getByTestId('row-score')).toHaveText('Match 83%');
    await expect(rowOf(page, REJECTED).getByTestId('row-score')).toHaveText(/Match \d+%/);
    expect(
      Number((await rowOf(page, SINGLE).getByTestId('row-score').textContent())?.match(/\d+/)?.[0]),
    ).toBeLessThan(80);
  });

  test('passes an axe scan, collapsed and with a proposal expanded', async ({ page }) => {
    await openReview(page);
    const scan = async () => {
      const results = await new AxeBuilder({ page })
        .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
        .analyze();
      return results.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical');
    };

    expect(await scan()).toEqual([]);

    await rowOf(page, TONE).getByTestId('row-toggle').click();
    await expect(rowOf(page, TONE).getByTestId('field-subtitle')).toBeVisible();
    expect(await scan()).toEqual([]);
  });

  test('keyboard shortcuts move, expand and show help', async ({ page }) => {
    await openReview(page);

    // Hints are visible and each shortcut has a button as well.
    await expect(page.getByTestId('review-hints')).toContainText('approve');
    await expect(list(page).first()).toHaveAttribute('aria-current', 'true');

    await page.keyboard.press('j');
    await expect(list(page).nth(1)).toHaveAttribute('aria-current', 'true');
    await expect(list(page).nth(1)).toBeFocused();
    await page.keyboard.press('k');
    await expect(list(page).first()).toHaveAttribute('aria-current', 'true');

    const toggle = list(page).first().getByTestId('row-toggle');
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    await page.keyboard.press('Space');
    await expect(toggle).toHaveAttribute('aria-expanded', 'true');
    await page.keyboard.press('Space');
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');

    await page.keyboard.press('?');
    await expect(page.getByTestId('review-help')).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('review-help')).toHaveCount(0);

    // Typing in a field never triggers a shortcut.
    await page.getByTestId('filter-min').focus();
    await page.keyboard.type('j');
    await expect(list(page).first()).toHaveAttribute('aria-current', 'true');
    await page.getByTestId('filter-min').fill('');
  });

  test('approves a single field of one proposal', async ({ page }) => {
    await openReview(page);
    const row = rowOf(page, SINGLE);
    await row.getByTestId('row-toggle').click();

    const button = row.locator('[data-testid^="field-approve-"]').first();
    const field = (await button.getAttribute('data-testid'))!.replace('field-approve-', '');
    await button.click();

    await expect(page.getByTestId('review-live')).toContainText(`${SINGLE}: applied ${field}.`);
    await expect(page.getByTestId('log-entry').first()).toContainText(
      `${SINGLE}: applied ${field}.`,
    );
  });

  test('rejects one book with the keyboard and it leaves the list', async ({ page }) => {
    await openReview(page);
    const before = await list(page).count();

    // Focus the row by clicking its score, then press r.
    await rowOf(page, REJECTED).getByTestId('row-score').click();
    await expect(rowOf(page, REJECTED)).toHaveAttribute('aria-current', 'true');
    await afterList(page, () => page.keyboard.press('r'));

    await expect(page.getByTestId('review-live')).toContainText(
      `Rejected the proposal for ${REJECTED}.`,
    );
    await expect(rowOf(page, REJECTED)).toHaveCount(0);
    await expect(list(page)).toHaveCount(before - 1);
    // Nothing else was touched.
    await expect(rowOf(page, TONE)).toHaveCount(1);
  });

  test('Approve all >= 80 applies the high scores and reports a stale field as skipped', async ({
    page,
  }) => {
    await openReview(page);

    // The proposal for "Quiet Orchard" holds a page count; edit it meanwhile.
    const two = rowOf(page, TWO);
    await two.getByTestId('row-toggle').click();
    await expect(two.getByTestId('field-pageCount')).toBeVisible();
    const href = await two.locator('a.title').getAttribute('href');
    const bookId = /\/books\/(\d+)$/.exec(href ?? '')?.[1];
    expect(bookId).toBeTruthy();

    const bearer = await token(page);
    const put = await page.request.put(`/api/v1/books/${bookId}/metadata`, {
      headers: { Authorization: `Bearer ${bearer}` },
      data: { pageCount: EDITED_PAGES, pageCountLocked: false },
    });
    expect(put.ok()).toBe(true);

    const before = await scores(page);
    expect(before.filter((s) => s < 80).length).toBeGreaterThan(0);

    await expect(page.getByTestId('bulk-start')).toHaveText('Approve all >= 90');
    await page.getByTestId('bulk-min').fill('80');
    await expect(page.getByTestId('bulk-start')).toHaveText('Approve all >= 80');
    await page.getByTestId('bulk-start').click();
    await expect(page.getByTestId('bulk-confirm')).toContainText(
      'Approve every pending proposal with a score of 80 or more? Locked and changed fields are skipped.',
    );
    await afterList(page, () => page.getByTestId('bulk-confirm-yes').click());

    await expect(page.getByTestId('review-live')).toContainText('Approve all finished:');
    const log = page.getByTestId('log-entry');
    await expect(log.filter({ hasText: `${TONE}: applied` })).toHaveCount(1);
    // The stale proposal applied what was still valid and skipped the edited field.
    const stale = log.filter({ hasText: `${TWO}: applied` });
    await expect(stale).toHaveCount(1);
    await expect(stale).toContainText('applied subtitle');
    await expect(stale).toContainText('Skipped: pageCount: changed since the proposal, kept.');

    // Only the low scores are left, untouched.
    await expect(rowOf(page, TONE)).toHaveCount(0);
    const after = await scores(page);
    expect(after.length).toBeGreaterThan(0);
    expect(after.every((s) => s < 80)).toBe(true);

    // The hand edit survived.
    const book = await page.request.get(`/api/v1/books/${bookId}`, {
      headers: { Authorization: `Bearer ${bearer}` },
    });
    expect(JSON.stringify(await book.json())).toContain(`"pageCount":${EDITED_PAGES}`);
  });

  test('OVERWRITE asks for confirmation before starting', async ({ page }) => {
    await openRefreshDialog(page);

    await page.getByTestId('mode-OVERWRITE').check();
    // Review defaults to on for Overwrite.
    await expect(page.getByTestId('refresh-review')).toBeChecked();
    await page.getByTestId('refresh-start').click();

    const confirm = page.getByTestId('refresh-confirm');
    await expect(confirm).toContainText('Overwrite existing metadata?');
    await expect(confirm).toContainText(
      'Overwrite replaces existing values with provider values. Locked fields and fields you edited manually are kept.',
    );
    await expect(page.getByTestId('refresh-confirm-yes')).toBeFocused();
    // Nothing started: no progress is shown behind the confirmation.
    await expect(page.getByTestId('refresh-progress')).toHaveCount(0);

    // Escape steps back to the form; the dialog stays open.
    await page.keyboard.press('Escape');
    await expect(confirm).toHaveCount(0);
    await expect(page.getByTestId('refresh-dialog')).toBeVisible();
    await expect(page.getByTestId('mode-OVERWRITE')).toBeChecked();

    // Cancel closes it and nothing was started.
    await page.getByTestId('refresh-close').click();
    await expect(page.getByTestId('refresh-dialog')).toHaveCount(0);
    await expect(page.getByTestId('refresh-open')).toBeFocused();
  });
});
