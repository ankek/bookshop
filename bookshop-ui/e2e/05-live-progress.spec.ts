import { type Request, type WebSocketRoute, expect, test } from '@playwright/test';

/**
 * Live progress over the push socket, and the polling fallback (A24).
 *
 * The task list refetches every 1.5 s, but only while the socket is down. No
 * test-build flag is needed to prove that: with the socket connected, any
 * `GET /api/v1/tasks` after the first load is a polling request, and the test
 * watches the network for exactly those.
 *
 * The socket is proxied with `routeWebSocket`, so the test can kill it from
 * the outside and refuse to let the client back in until it chooses to.
 */

/** Longer than the 1.5 s list poll and the shell's 4 s heartbeat combined. */
const QUIET_WINDOW_MS = 6_000;

const isTaskListGet = (request: Request): boolean =>
  request.method() === 'GET' && new URL(request.url()).pathname === '/api/v1/tasks';

test.describe('Live progress', () => {
  test('push replaces polling while connected, polling covers a dead socket, reconnect refetches', async ({
    page,
    context,
  }) => {
    test.setTimeout(90_000);

    // --- the proxied socket --------------------------------------------------
    let allowConnections = true;
    let current: WebSocketRoute | null = null;
    /** Epoch ms of the last `authenticated` the server sent, i.e. when the client became "connected". */
    let authenticatedAt = 0;
    let openedSockets = 0;

    await page.routeWebSocket(/\/ws$/, (ws) => {
      if (!allowConnections) {
        // Server unreachable: the client sees an immediate close and backs off.
        void ws.close({ code: 1011, reason: 'e2e: socket killed' });
        return;
      }
      openedSockets++;
      current = ws;
      const server = ws.connectToServer();
      ws.onMessage((message) => server.send(message));
      server.onMessage((message) => {
        if (typeof message === 'string' && message.includes('authenticated')) {
          authenticatedAt = Date.now();
        }
        ws.send(message);
      });
      server.onClose(() => {
        if (current === ws) void ws.close();
      });
    });

    const listGets: number[] = [];
    page.on('request', (request) => {
      if (isTaskListGet(request)) listGets.push(Date.now());
    });

    // --- connected: the first load, then silence -------------------------------
    await page.goto('/tasks');
    await expect(page.getByRole('heading', { name: 'Tasks' }).first()).toBeVisible();
    await expect.poll(() => authenticatedAt, { timeout: 15_000 }).toBeGreaterThan(0);
    await expect.poll(() => listGets.length).toBeGreaterThanOrEqual(1);
    // Let the initial fetches (page and shell heartbeat) settle before counting.
    await page.waitForTimeout(500);

    const scans = page.getByRole('row').filter({ hasText: 'Library scan' });
    const scansBefore = await scans.count();
    const getsBefore = listGets.length;

    // A real scan, started from a second tab of the same session. Its progress
    // must reach this tab through the socket alone.
    const other = await context.newPage();
    await other.goto('/libraries');
    await other.getByRole('button', { name: 'Scan now' }).click();

    await expect(scans).toHaveCount(scansBefore + 1, { timeout: 30_000 });
    await expect(scans.first()).toContainText('completed', { timeout: 30_000 });
    await other.close();

    await page.waitForTimeout(QUIET_WINDOW_MS);
    expect(listGets.length - getsBefore, 'no GET /api/v1/tasks while the socket is connected').toBe(
      0,
    );

    // --- killed: polling resumes within 5 s ------------------------------------
    allowConnections = false;
    const killedAt = Date.now();
    await current!.close({ code: 1011, reason: 'e2e: socket killed' });

    await expect
      .poll(() => listGets.filter((t) => t >= killedAt).length, {
        timeout: 5_000,
        message: 'polling resumes within 5 s of the socket dying',
      })
      .toBeGreaterThanOrEqual(1);

    // ...and keeps going while the socket stays dead.
    await expect
      .poll(() => listGets.filter((t) => t >= killedAt).length, { timeout: 5_000 })
      .toBeGreaterThanOrEqual(2);

    // --- reconnect: one refetch, then silence again ------------------------------
    const socketsBefore = openedSockets;
    const authBefore = authenticatedAt;
    allowConnections = true;

    await expect
      .poll(() => authenticatedAt, { timeout: 30_000, message: 'client reconnects' })
      .toBeGreaterThan(authBefore);
    expect(openedSockets).toBeGreaterThan(socketsBefore);

    // Polling is gated off the moment the socket is authenticated again, so a
    // list GET after that instant is the reconnect refetch.
    const reconnectedAt = authenticatedAt;
    await expect
      .poll(() => listGets.filter((t) => t >= reconnectedAt).length, {
        timeout: 5_000,
        message: 'reconnect refetches the task list',
      })
      .toBeGreaterThanOrEqual(1);

    const afterRefetch = listGets.length;
    await page.waitForTimeout(QUIET_WINDOW_MS);
    expect(listGets.length - afterRefetch, 'polling stays off after reconnect').toBe(0);
  });
});
