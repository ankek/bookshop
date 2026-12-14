import AxeBuilder from '@axe-core/playwright';
import { type Locator, type Page, expect, test } from '@playwright/test';

import { ADMIN } from './support/env';

/**
 * Multi-select and bulk edit (feature 004, US5): rows are selected with the
 * checkbox, with Shift for a range and from the keyboard; the bulk dialog sets
 * a series, adds a tag and locks a group; the server stores the values with
 * MANUAL provenance and the lock, and writes one audit row that names the
 * fields and counts but never the values typed (FR-029, DEC-077). A second run
 * does the whole select, open, fill, review and confirm flow from the keyboard.
 * The 500-id limit is covered in Go.
 *
 * Books are whatever the first rows of the list are, so the spec does not
 * depend on which books earlier specs touched; their ids are read from the
 * rows. This spec runs last (15).
 *
 * State left behind: the first three books of the list have the series
 * SERIES, the tag TAG and a locked series group; the next two have the tag
 * KEY_TAG and a locked tags group. All edited groups are MANUAL.
 */
const SERIES = 'Bulk Edit E2E Saga';
const TAG = 'bulk-e2e-tag';
const KEY_TAG = 'bulk-e2e-keyboard-tag';

test.describe.configure({ mode: 'serial' });

const rows = (page: Page): Locator => page.locator('tr[data-testid^="row-"]');
const bar = (page: Page): Locator => page.getByTestId('selection-bar');
const live = (page: Page): Locator => page.getByTestId('selection-live');

async function openList(page: Page) {
  await page.goto('/books');
  await page.getByRole('button', { name: 'List', exact: true }).click();
  await expect(rows(page).first()).toBeVisible();
  expect(await rows(page).count()).toBeGreaterThanOrEqual(6);
}

async function idOf(row: Locator): Promise<number> {
  const testid = await row.getAttribute('data-testid');
  return Number(/^row-(\d+)$/.exec(testid ?? '')?.[1]);
}

async function idsOf(page: Page, from: number, to: number): Promise<number[]> {
  const ids: number[] = [];
  for (let i = from; i <= to; i++) ids.push(await idOf(rows(page).nth(i)));
  return ids;
}

// One login for the file: the login rate limit is 10 a minute per address.
let cached: string | null = null;

async function token(page: Page): Promise<string> {
  cached ??= await page.evaluate(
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
  return cached;
}

interface Stored {
  seriesName: string | null;
  tags: string[];
  seriesLocked: boolean;
  tagsLocked: boolean;
  fieldSources: Record<string, string | null>;
}

async function stored(page: Page, id: number): Promise<Stored> {
  const res = await page.request.get(`/api/v1/books/${id}`, {
    headers: { Authorization: `Bearer ${await token(page)}` },
  });
  expect(res.ok()).toBe(true);
  return ((await res.json()) as { metadata: Stored }).metadata;
}

interface AuditRow {
  action: string;
  details: Record<string, unknown>;
}

async function bulkAudit(page: Page): Promise<AuditRow[]> {
  const res = await page.request.get(
    '/api/v1/audit-logs?action=METADATA_BULK_EDIT&sort=occurredAt,desc',
    {
      headers: { Authorization: `Bearer ${await token(page)}` },
    },
  );
  expect(res.ok()).toBe(true);
  return ((await res.json()) as { content: AuditRow[] }).content;
}

async function axe(page: Page) {
  const results = await new AxeBuilder({ page })
    .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa'])
    .analyze();
  return results.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical');
}

test.describe('Multi-select and bulk edit', () => {
  test('selects with the checkbox and with Shift for a range', async ({ page }) => {
    await openList(page);
    await expect(bar(page)).toHaveCount(0);
    await expect(page.getByTestId('selection-hints')).toBeVisible();

    const [a, , c, d] = await idsOf(page, 0, 3);
    await page.getByTestId(`select-${a}`).click();
    await expect(page.getByTestId('selection-count')).toHaveText('1 selected');
    await expect(live(page)).toContainText('1');

    // Shift extends from the last toggled row to the clicked one.
    await page.getByTestId(`select-${c}`).click({ modifiers: ['Shift'] });
    await expect(page.getByTestId('selection-count')).toHaveText('3 selected');
    await expect(rows(page).nth(1)).toHaveClass(/picked/);

    // A plain click toggles one row off.
    await page.getByTestId(`select-${c}`).click();
    await expect(page.getByTestId('selection-count')).toHaveText('2 selected');
    await page.getByTestId(`select-${d}`).check();
    await expect(page.getByTestId('selection-count')).toHaveText('3 selected');

    // The header checkbox selects the page, then clears it.
    await page.getByTestId('select-page').check();
    const all = await rows(page).count();
    await expect(page.getByTestId('selection-count')).toHaveText(`${all} selected`);
    await page.getByTestId('select-page').uncheck();
    await expect(bar(page)).toHaveCount(0);
  });

  test('selects with the keyboard: Space, arrows, Shift+Space, Ctrl+A and Esc', async ({
    page,
  }) => {
    await openList(page);

    await rows(page).first().focus();
    await page.keyboard.press('Space');
    await expect(page.getByTestId('selection-count')).toHaveText('1 selected');
    await page.keyboard.press('ArrowDown');
    await expect(rows(page).nth(1)).toBeFocused();
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('ArrowDown');
    await expect(rows(page).nth(3)).toBeFocused();
    await page.keyboard.press('Shift+Space');
    await expect(page.getByTestId('selection-count')).toHaveText('4 selected');
    await page.keyboard.press('ArrowUp');
    await page.keyboard.press('Space');
    await expect(page.getByTestId('selection-count')).toHaveText('3 selected');

    await page.keyboard.press('Control+a');
    const all = await rows(page).count();
    await expect(page.getByTestId('selection-count')).toHaveText(`${all} selected`);

    await page.keyboard.press('Escape');
    await expect(bar(page)).toHaveCount(0);
    await expect(live(page)).toContainText('cleared', { ignoreCase: true });
  });

  test('bulk sets a series, adds a tag and locks the series; stored as Manual', async ({
    page,
  }) => {
    await openList(page);
    const ids = await idsOf(page, 0, 2);
    const before = await bulkAudit(page);

    await page.getByTestId(`select-${ids[0]}`).click();
    await page.getByTestId(`select-${ids[2]}`).click({ modifiers: ['Shift'] });
    await expect(page.getByTestId('selection-count')).toHaveText('3 selected');
    await page.getByTestId('bulk-edit-open').click();

    await expect(page.getByTestId('bulk-title')).toHaveText('Edit 3 books');
    // Nothing chosen yet: Review explains instead of continuing.
    await page.getByTestId('bulk-review').click();
    await expect(page.getByTestId('bulk-nothing')).toBeVisible();

    await page.getByTestId('bulk-value-seriesName').fill(SERIES);
    await expect(page.getByTestId('bulk-apply-seriesName')).toBeChecked();
    await page.getByTestId('bulk-add-tags').fill(TAG);
    await page.getByTestId('bulk-add-tags').press('Enter');
    await expect(page.getByTestId(`bulk-add-tags-remove-${TAG}`)).toBeVisible();
    await page.getByTestId('bulk-lock-series').selectOption('lock');

    // The same value in Add and Remove is refused before the server is asked.
    await page.getByTestId('bulk-remove-tags').fill(TAG);
    await page.getByTestId('bulk-remove-tags').press('Enter');
    await expect(page.getByTestId('bulk-conflict')).toBeVisible();
    await expect(page.getByTestId('bulk-review')).toBeDisabled();
    await page.getByTestId(`bulk-remove-tags-remove-${TAG}`).click();
    await expect(page.getByTestId('bulk-conflict')).toHaveCount(0);

    expect(await axe(page)).toEqual([]);

    await page.getByTestId('bulk-review').click();
    await expect(page.getByTestId('bulk-confirm-count')).toContainText('3');
    await expect(page.getByTestId('bulk-confirm-text')).toContainText('Series');
    expect(await axe(page)).toEqual([]);
    await page.getByTestId('bulk-confirm').click();

    await expect(page.getByTestId('bulk-dialog')).toHaveCount(0);
    await expect(bar(page)).toHaveCount(0);
    await expect(live(page)).toContainText('3');

    for (const id of ids) {
      const m = await stored(page, id);
      expect(m.seriesName).toBe(SERIES);
      expect(m.tags).toContain(TAG);
      expect(m.seriesLocked).toBe(true);
      // An edited group is locked by the edit itself, as for a single save.
      expect(m.tagsLocked).toBe(true);
      expect(m.fieldSources['series']).toBe('MANUAL');
      expect(m.fieldSources['tags']).toBe('MANUAL');
    }

    // One audit row: field names and counts, never the values typed.
    const after = await bulkAudit(page);
    expect(after.length).toBe(before.length + 1);
    const row = after[0];
    expect(row.action).toBe('METADATA_BULK_EDIT');
    const text = JSON.stringify(row.details);
    expect(text).toContain('series');
    expect(text).toContain('tags');
    expect(text).toContain('3');
    expect(text).not.toContain(SERIES);
    expect(text).not.toContain(TAG);

    // The edited values show on the list after the refresh.
    await expect(rows(page).first()).toContainText(SERIES);
  });

  test('keyboard-only: select, open, fill, review and confirm', async ({ page }) => {
    await openList(page);
    const ids = await idsOf(page, 3, 4);
    const before = await bulkAudit(page);

    // Select rows 4 and 5 with Space and the arrow keys.
    await rows(page).nth(3).focus();
    await page.keyboard.press('Space');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Space');
    await expect(page.getByTestId('selection-count')).toHaveText('2 selected');

    // Open the dialog with Enter; focus lands inside it.
    await page.getByTestId('bulk-edit-open').focus();
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('bulk-title')).toHaveText('Edit 2 books');
    await expect(page.getByTestId('bulk-dialog').locator(':focus')).toHaveCount(1);

    // Esc inside the dialog closes only the dialog, the selection stays; reopen.
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('bulk-dialog')).toHaveCount(0);
    await expect(page.getByTestId('bulk-edit-open')).toBeFocused();
    await expect(page.getByTestId('selection-count')).toHaveText('2 selected');
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('bulk-dialog')).toBeVisible();

    // Add a tag by typing and Enter; choose "Lock" on tags with the arrow keys.
    await page.getByTestId('bulk-add-tags').focus();
    await page.keyboard.type(KEY_TAG);
    await page.keyboard.press('Enter');
    await expect(page.getByTestId(`bulk-add-tags-remove-${KEY_TAG}`)).toBeVisible();
    await page.getByTestId('bulk-lock-tags').focus();
    await page.keyboard.press('ArrowDown');
    await expect(page.getByTestId('bulk-lock-tags')).toHaveValue('lock');

    // Review, step back with Esc, review again, confirm with Enter.
    await page.getByTestId('bulk-review').focus();
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('bulk-confirm')).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(page.getByTestId('bulk-dialog')).toBeVisible();
    await expect(page.getByTestId('bulk-confirm')).toHaveCount(0);
    await page.getByTestId('bulk-review').focus();
    await page.keyboard.press('Enter');
    await expect(page.getByTestId('bulk-confirm')).toBeFocused();
    await page.keyboard.press('Enter');

    await expect(page.getByTestId('bulk-dialog')).toHaveCount(0);
    await expect(bar(page)).toHaveCount(0);

    for (const id of ids) {
      const m = await stored(page, id);
      expect(m.tags).toContain(KEY_TAG);
      expect(m.tagsLocked).toBe(true);
      expect(m.fieldSources['tags']).toBe('MANUAL');
    }

    const after = await bulkAudit(page);
    expect(after.length).toBe(before.length + 1);
    const text = JSON.stringify(after[0].details);
    expect(text).toContain('tags');
    expect(text).not.toContain(KEY_TAG);
  });

  test('passes an axe scan with a selection, in list and grid layout', async ({ page }) => {
    await openList(page);
    await page.getByTestId('select-page').check();
    await expect(bar(page)).toBeVisible();
    expect(await axe(page)).toEqual([]);

    // The grid too, with a selection: its author line uses --ink-faint, which
    // failed contrast (3.15:1) until the token was raised to >= 4.5:1.
    await page.getByRole('group', { name: 'Layout' }).getByRole('button', { name: 'Grid' }).click();
    await expect(page.getByTestId('select-page')).toHaveCount(0);
    await expect(bar(page)).toBeVisible();
    expect(await axe(page)).toEqual([]);
  });
});
