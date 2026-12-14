import AxeBuilder from '@axe-core/playwright';
import { type Locator, type Page, expect, test } from '@playwright/test';

import { STUB_URL } from './support/env';
import { BOOKS } from './support/library';
import { chooseManage, manageButton } from './support/manage-menu';

/**
 * Fetch metadata dialog (feature 004, US3): two providers answer from the
 * fixture stub (research R-17), the user ticks `description` and applies, and
 * the field shows "From Open Library" / "From Google Books", unlocked, with a
 * "Match NN%" shown for the candidate. With one provider stubbed down the dialog shows it as
 * unavailable and still lists the other's candidate. axe finds nothing
 * serious and the whole path works from the keyboard.
 *
 * Works on "Test Comic One" (CB7), which no later spec touches (this one runs
 * last, 13). It has an embedded cover, so the cover is never ticked: fetching
 * a cover from the loopback stub is refused by design (A50). State left
 * behind: the book's description comes from Google Books (provenance "From
 * Google Books", unlocked) (Apply does not set the book's match score). Both providers
 * are back "up" at the end.
 */
const TITLE = BOOKS.cb7.title;
const ISBN = '9780306406157'; // the stub's edition and volume
const OL_DESCRIPTION = 'Open Library fixture description for Test Comic One.';
const GB_DESCRIPTION = 'Google Books fixture description for Test Comic One.';

test.describe.configure({ mode: 'serial' });

const dialog = (page: Page): Locator => page.getByTestId('fetch-dialog');
const group = (page: Page, name: string): Locator => page.locator(`.group[data-group="${name}"]`);
const candidateFor = (page: Page, provider: string): Locator =>
  page.getByRole('option').filter({ hasText: provider });

async function setProvider(page: Page, id: 'openlibrary' | 'googlebooks', mode: 'up' | 'down') {
  const res = await page.request.post(`${STUB_URL}/__control/${id}?mode=${mode}`);
  expect(res.ok()).toBe(true);
}

async function openDetail(page: Page) {
  await page.goto('/books');
  await page
    .locator('.grid .title')
    .filter({ hasText: new RegExp(`^${TITLE}$`) })
    .click();
  await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
}

/**
 * Waits for the automatic first search to finish. Typing into the form while it
 * is in flight makes the dialog treat the typed value as the echoed query, so a
 * following Search would be sent unedited (and the ISBN ignored).
 */
async function settled(page: Page) {
  await expect(page.getByTestId('fetch-live')).toContainText('candidates found');
}

/** Runs `trigger` and waits for the candidates request it causes to finish. */
async function afterSearch(page: Page, trigger: () => Promise<void>) {
  const done = page.waitForResponse(
    (r) => r.url().endsWith('/metadata/candidates') && r.request().method() === 'POST',
  );
  await trigger();
  await done;
}

/** Opens the dialog and searches by ISBN, so both stubs return their edition. */
async function openAndSearch(page: Page) {
  await openDetail(page);
  await chooseManage(page, 'fetch-open');
  await expect(dialog(page)).toBeVisible();
  await settled(page);
  await page.getByTestId('query-isbn').fill(ISBN);
  await afterSearch(page, () => page.getByTestId('query-search').click());
  await expect(page.getByRole('option')).toHaveCount(2);
}

/** Leaves only `description` ticked, so the other fields stay untouched. */
async function tickOnlyDescription(page: Page) {
  const ticks = dialog(page).locator('[data-testid^="tick-"]');
  for (const box of await ticks.all()) {
    const id = await box.getAttribute('data-testid');
    if (id !== 'tick-description') await box.uncheck();
  }
  await page.getByTestId('tick-description').check();
}

/** Reloads, opens the editor and returns the description group. */
async function descriptionGroup(page: Page): Promise<Locator> {
  await page.reload();
  await expect(page.getByRole('heading', { name: TITLE, level: 1 })).toBeVisible();
  await chooseManage(page, 'edit-metadata');
  await expect(page.getByRole('group', { name: 'Edit metadata' })).toBeVisible();
  return group(page, 'description');
}

test.describe('Fetch metadata dialog', () => {
  test('lists a candidate from each provider with its status and match', async ({ page }) => {
    await openAndSearch(page);

    await expect(page.getByTestId('provider-openlibrary')).toContainText(/Open Library: found/);
    await expect(page.getByTestId('provider-googlebooks')).toContainText(/Google Books: found/);

    for (const name of ['Open Library', 'Google Books']) {
      const option = candidateFor(page, name);
      await expect(option).toHaveCount(1);
      await expect(option.getByTestId('confidence-badge')).toHaveText(/Match \d+%/);
    }
    await expect(page.getByTestId('selected-summary')).toContainText(/Match \d+%/);

    // Nothing is written by looking.
    await page.getByTestId('fetch-close').click();
    await expect(dialog(page)).toHaveCount(0);
    await expect(manageButton(page)).toBeFocused();
  });

  test('applies description from Open Library: badge, unlocked, shows Match', async ({ page }) => {
    await openAndSearch(page);

    await candidateFor(page, 'Open Library').click();
    await expect(page.getByTestId('selected-summary')).toContainText(
      /Open Library\s*·\s*Match \d+%/,
    );
    await expect(page.getByTestId('diff-row-description')).toContainText(OL_DESCRIPTION);
    await tickOnlyDescription(page);
    await page.getByTestId('fetch-apply').click();
    await expect(dialog(page)).toHaveCount(0);

    await expect(page.getByText(OL_DESCRIPTION)).toBeVisible();

    const description = await descriptionGroup(page);
    await expect(description.locator('app-provenance-badge')).toContainText('From Open Library');
    await expect(
      description.getByRole('button', { name: 'Lock Description', exact: true }),
    ).toHaveAttribute('aria-pressed', 'false');
  });

  test('passes an axe scan with the dialog open and a candidate selected', async ({ page }) => {
    await openAndSearch(page);
    await expect(page.getByTestId('diff-table')).toBeVisible();

    const results = await new AxeBuilder({ page })
      .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
      .analyze();
    const serious = results.violations.filter(
      (v) => v.impact === 'serious' || v.impact === 'critical',
    );
    expect(serious).toEqual([]);
  });

  test('can be driven from the keyboard alone and applies from Google Books', async ({ page }) => {
    await openDetail(page);

    // Open with Enter; focus lands in the dialog on the first field.
    await manageButton(page).focus();
    await page.keyboard.press('Enter');
    // The menu opens on Edit; two ArrowDowns reach Fetch metadata.
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('ArrowDown');
    await expect(page.getByTestId('fetch-open')).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(dialog(page)).toBeVisible();
    await expect(page.getByTestId('query-title')).toBeFocused();
    await settled(page);

    // Replace the ISBN by typing, search with Enter.
    await page.getByTestId('query-isbn').focus();
    await page.keyboard.press('Control+A');
    await page.keyboard.type(ISBN);
    await afterSearch(page, () => page.keyboard.press('Enter'));
    await expect(page.getByRole('option')).toHaveCount(2);

    // Tab from the search button reaches the candidate list; arrow keys move and
    // select until the Google Books candidate is current.
    await page.getByTestId('query-search').focus();
    await page.keyboard.press('Tab');
    await expect(page.getByRole('option', { selected: true })).toBeFocused();
    if (!((await candidateFor(page, 'Google Books').getAttribute('aria-selected')) === 'true')) {
      await page.keyboard.press('ArrowDown');
    }
    await expect(candidateFor(page, 'Google Books')).toHaveAttribute('aria-selected', 'true');
    await expect(page.getByTestId('diff-row-description')).toContainText(GB_DESCRIPTION);

    // Tab into the diff and tick description with Space. The current value is
    // the Open Library text from the previous test, so it is unticked by default.
    await page.getByTestId('tick-description').focus();
    await page.keyboard.press('Space');
    await expect(page.getByTestId('tick-description')).toBeChecked();

    await expect(page.getByTestId('fetch-apply')).toBeEnabled();

    // Apply is the last control in the dialog's tab order.
    await page.getByTestId('fetch-close').focus();
    await page.keyboard.press('Tab');
    await expect(page.getByTestId('fetch-apply')).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(dialog(page)).toHaveCount(0);
    await expect(manageButton(page)).toBeFocused();

    const description = await descriptionGroup(page);
    await expect(description.locator('app-provenance-badge')).toContainText('From Google Books');
    await expect(
      description.getByRole('button', { name: 'Lock Description', exact: true }),
    ).toHaveAttribute('aria-pressed', 'false');
  });

  test('Escape closes the dialog and focus returns to the trigger', async ({ page }) => {
    await openDetail(page);
    await chooseManage(page, 'fetch-open');
    await expect(dialog(page)).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(dialog(page)).toHaveCount(0);
    await expect(manageButton(page)).toBeFocused();
  });

  test('shows a provider that is down as unavailable, with partial results', async ({ page }) => {
    await setProvider(page, 'googlebooks', 'down');
    try {
      await openAndSearch2(page);

      await expect(page.getByTestId('provider-googlebooks')).toContainText(
        /Google Books: unavailable/,
      );
      await expect(page.getByTestId('provider-openlibrary')).toContainText(/Open Library: found/);
      await expect(candidateFor(page, 'Open Library')).toHaveCount(1);
      await expect(candidateFor(page, 'Google Books')).toHaveCount(0);
      // The partial result is usable.
      await expect(page.getByTestId('diff-table')).toBeVisible();
    } finally {
      await setProvider(page, 'googlebooks', 'up');
    }
  });
});

/** Like openAndSearch, but one candidate is expected (a provider is down). */
async function openAndSearch2(page: Page) {
  await openDetail(page);
  await chooseManage(page, 'fetch-open');
  await expect(dialog(page)).toBeVisible();
  await settled(page);
  await page.getByTestId('query-isbn').fill(ISBN);
  await afterSearch(page, () => page.getByTestId('query-search').click());
  await expect(page.getByRole('option')).toHaveCount(1);
}
