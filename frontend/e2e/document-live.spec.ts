import { expect, test, type Page } from 'playwright/test';

import { execFileSync } from 'node:child_process';

import {
  expireUserSessions,
  loginUser,
  registerUser,
  testDatabaseUrl,
  uniqueEmail,
} from './helpers';

/** End-to-end coverage of the live document stream against the real backend; nothing is stubbed. */

function runSql(sql: string): void {
  execFileSync('psql', [testDatabaseUrl(), '-v', 'ON_ERROR_STOP=1'], {
    input: sql,
    stdio: 'pipe',
  });
}

function seedDocument(email: string, id: string, filename: string): void {
  runSql(`
    INSERT INTO documents
      (id, user_id, original_filename, storage_key, mime_type, file_extension,
       file_size_bytes, sha256, upload_status, processing_status, deletion_status)
    VALUES
      ('${id}',
       (SELECT id FROM users WHERE email = '${email}'),
       '${filename}',
       'users/seeded/${id}',
       'application/pdf',
       '.pdf',
       2048,
       repeat('a', 64),
       'uploaded',
       'pending',
       'active');
  `);
}

/** Persisted state changes the way the worker would, so the stream has a real change to report. */
function moveProcessing(id: string, status: 'extracting' | 'summarizing' | 'completed'): void {
  const completedAt = status === 'completed' ? 'now()' : 'NULL';
  runSql(`
    UPDATE documents
    SET processing_status = '${status}', completed_at = ${completedAt}, updated_at = now()
    WHERE id = '${id}';
  `);
}

/** Hides and shows the document the way a backgrounded tab does, which the browser will not do. */
function setVisibility(page: Page, state: 'visible' | 'hidden'): Promise<void> {
  return page.evaluate((visibility) => {
    Object.defineProperty(document, 'visibilityState', {
      value: visibility,
      configurable: true,
    });
    document.dispatchEvent(new Event('visibilitychange'));
  }, state);
}

function documentRow(page: Page, viewport: string, filename: string) {
  return viewport === 'desktop'
    ? page.getByRole('row', { name: new RegExp(filename) })
    : page.getByRole('listitem').filter({ hasText: filename });
}

function noHorizontalOverflow(page: Page): Promise<boolean> {
  return page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
}

function countEventStreamRequests(page: Page): () => number {
  let requests = 0;
  page.on('request', (request) => {
    if (request.url().includes('/documents/events')) {
      requests += 1;
    }
  });
  return () => requests;
}

const FILENAME = 'live-report.pdf';

for (const viewport of [
  { name: 'desktop', width: 1440, height: 900 },
  { name: 'mobile', width: 375, height: 812 },
]) {
  test.describe(`${viewport.name} live document updates`, () => {
    test.beforeEach(async ({ page }) => {
      await page.setViewportSize({ width: viewport.width, height: viewport.height });
    });

    test('applies a persisted state change without a reload and reconciles a hidden tab', async ({
      page,
    }) => {
      const email = uniqueEmail(`live-stream-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      const id = crypto.randomUUID();
      seedDocument(email, id, FILENAME);

      await page.goto('/library');
      await expect(page.getByRole('heading', { name: 'Document library' })).toBeFocused();
      await expect(page.getByText('Live updates on')).toBeVisible();
      const row = documentRow(page, viewport.name, FILENAME);
      await expect(row).toContainText('Pending');
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-096/implementation/${viewport.name}/library-live-pending.png`,
        fullPage: true,
      });

      moveProcessing(id, 'extracting');
      await expect(row).toContainText('Extracting');

      // The tab is backgrounded while the persisted state changes, so the return reconciles it.
      await setVisibility(page, 'hidden');
      await expect(page.getByText('Live updates on')).toBeHidden();
      moveProcessing(id, 'completed');
      await setVisibility(page, 'visible');

      await expect(row).toContainText('Completed');
      await expect(
        page.getByRole('status').filter({ hasText: 'finished processing' }),
      ).toBeVisible();
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-096/implementation/${viewport.name}/library-live-reconciled.png`,
        fullPage: true,
      });

      await page.getByRole('link', { name: `View details for ${FILENAME}` }).click();
      await expect(page.getByRole('heading', { name: 'Document details' })).toBeFocused();
      await expect(page.getByText('No summary is available for this document yet.')).toBeVisible();
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-096/implementation/${viewport.name}/details-live-completed.png`,
        fullPage: true,
      });
    });

    test('falls back to bounded polling when the stream cannot connect', async ({ page }) => {
      const email = uniqueEmail(`live-fallback-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      const id = crypto.randomUUID();
      seedDocument(email, id, FILENAME);

      await page.route('**/documents/events', (route) => route.abort());
      await page.goto('/library');
      await expect(
        page.getByText('Live updates unavailable. Refreshing every 5 seconds.'),
      ).toBeVisible({ timeout: 15_000 });
      const row = documentRow(page, viewport.name, FILENAME);
      await expect(row).toContainText('Pending');
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-096/implementation/${viewport.name}/library-live-fallback.png`,
        fullPage: true,
      });

      // The fallback still reads authoritative state, so a persisted change reaches the row.
      moveProcessing(id, 'extracting');
      await expect(row).toContainText('Extracting');
      await page.unroute('**/documents/events');
    });

    test('releases the stream when the session expires', async ({ page }) => {
      const email = uniqueEmail(`live-expiry-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      const id = crypto.randomUUID();
      seedDocument(email, id, FILENAME);

      await page.goto('/library');
      await expect(page.getByText('Live updates on')).toBeVisible();

      const streamRequests = countEventStreamRequests(page);
      expireUserSessions(email);
      // An open stream keeps its session server side, so the refusal arrives with the reconnect.
      await setVisibility(page, 'hidden');
      await setVisibility(page, 'visible');

      await expect(page.getByText('Your session has ended.')).toBeVisible();
      await expect(
        page.getByRole('status').filter({ hasText: 'session has expired' }),
      ).toBeVisible();
      await expect(page.getByText('Live updates on')).toBeHidden();
      const requestsAfterExpiry = streamRequests();
      await page.waitForTimeout(2000);
      expect(streamRequests()).toBe(requestsAfterExpiry);
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-096/implementation/${viewport.name}/library-live-expired.png`,
        fullPage: true,
      });
    });
  });
}
