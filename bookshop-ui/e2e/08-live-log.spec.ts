import { type Page, expect, test } from '@playwright/test';

import { READER } from './support/env';

/**
 * The administrator's live server log, and the doors that stay shut to
 * everyone else.
 *
 * The server replays its ring buffer when `/queue/log` is subscribed, then
 * streams deltas. Lines are not announced to screen readers: a log that
 * writes several lines a second inside a live region would drown the user.
 */

const LINES = '[aria-label="Log lines"] > li';

/** Logs in over HTTP and returns the access token, as the client would hold it. */
async function readerToken(page: Page): Promise<string> {
  const response = await page.request.post('/api/v1/auth/login', {
    data: { username: READER.username, password: READER.password },
  });
  expect(response.ok()).toBe(true);
  return ((await response.json()) as { accessToken: string }).accessToken;
}

test.describe('Live log, as an administrator', () => {
  test('shows the backlog, then new lines as the server logs them', async ({ page, context }) => {
    test.setTimeout(60_000);

    await page.goto('/logs');
    await expect(page.getByRole('heading', { name: 'Server log' })).toBeVisible();
    await expect(page.getByRole('status')).toContainText('Live');

    // The backlog: the server has been logging since it booted.
    const lines = page.locator(LINES);
    await expect(lines.first()).toBeVisible();
    const backlog = await lines.count();
    expect(backlog).toBeGreaterThan(0);

    // New lines: every API request is logged (`msg=request path=...`). The
    // view keeps at most 500 lines, so once the backlog is full the count can no
    // longer grow; look for one specific line instead, from a request to a path
    // nobody else uses.
    const marker = `/api/v1/__e2e-live-log-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
    const other = await context.newPage();
    await other.goto('/books');
    await expect(other.getByRole('heading', { level: 1 })).toBeVisible();
    await other.request.get(marker);

    const mine = lines.filter({ hasText: marker });
    await expect(mine.first(), 'the new request appears without a reload').toBeVisible();
    await other.close();

    // Clearing empties the view; it stays live afterwards. Other traffic may
    // add lines straight away, so assert that the marked line is gone rather
    // than that the list is empty.
    await page.getByRole('button', { name: 'Clear' }).click();
    await expect(mine).toHaveCount(0);
  });

  test('does not put the lines in an aria-live region', async ({ page }) => {
    await page.goto('/logs');
    const list = page.getByRole('list', { name: 'Log lines' });
    await expect(list).toBeVisible();

    // The list and every ancestor: no aria-live, or an explicit "off".
    const live = await list.evaluate((el) => {
      const found: string[] = [];
      for (let node: Element | null = el; node; node = node.parentElement) {
        const value = node.getAttribute('aria-live');
        if (value !== null && value !== 'off') found.push(`${node.tagName}=${value}`);
        if (node.getAttribute('role') === 'log' || node.getAttribute('role') === 'status') {
          found.push(`${node.tagName}[role=${node.getAttribute('role')}]`);
        }
      }
      return found;
    });
    expect(live, 'no live region on or above the lines').toEqual([]);

    // The status line is a live region of its own, and is not the lines' parent.
    const status = page.getByRole('status');
    await expect(status).toBeVisible();
    expect(await status.locator('li').count()).toBe(0);
    expect(await list.locator('[aria-live]:not([aria-live="off"])').count()).toBe(0);
  });
});

test.describe('Live log, as a reader', () => {
  test.use({ storageState: { cookies: [], origins: [] } });

  test('cannot route to /logs', async ({ page }) => {
    await page.goto('/login');
    await page.getByLabel('Username').fill(READER.username);
    await page.getByLabel('Password').fill(READER.password);
    await page.getByRole('button', { name: 'Sign in' }).click();
    await expect(page).toHaveURL(/\/books$/);

    await page.goto('/logs');
    await expect(page).toHaveURL(/\/books$/);
    await expect(page.getByRole('heading', { name: 'Server log' })).toHaveCount(0);
    await expect(
      page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Logs' }),
    ).toHaveCount(0);
  });

  test('cannot subscribe to /queue/log: the socket closes 4403', async ({ page }) => {
    await page.goto('/login');
    const token = await readerToken(page);

    const outcome = await page.evaluate(
      (accessToken) =>
        new Promise<{ code: number; topics: string[] }>((resolve, reject) => {
          const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:';
          const socket = new WebSocket(`${scheme}//${location.host}/ws`);
          const topics: string[] = [];
          const timer = setTimeout(() => reject(new Error('socket never closed')), 10_000);
          socket.onopen = () => socket.send(JSON.stringify({ type: 'auth', token: accessToken }));
          socket.onmessage = (event) => {
            const envelope = JSON.parse(String(event.data)) as { topic: string };
            topics.push(envelope.topic);
            if (envelope.topic.endsWith('/authenticated')) {
              socket.send(JSON.stringify({ type: 'subscribe', topic: '/queue/log' }));
            }
          };
          socket.onclose = (event) => {
            clearTimeout(timer);
            resolve({ code: event.code, topics });
          };
        }),
      token,
    );

    expect(outcome.code).toBe(4403);
    // No log line ever reached the reader before the door closed.
    expect(outcome.topics.filter((t) => t === '/queue/log')).toEqual([]);
  });
});
