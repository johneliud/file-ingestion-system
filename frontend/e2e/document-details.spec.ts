import { expect, test, type Page } from 'playwright/test';

import { execFileSync } from 'node:child_process';

import { loginUser, registerUser, testDatabaseUrl, uniqueEmail } from './helpers';

function runSql(sql: string): void {
  execFileSync('psql', [testDatabaseUrl(), '-v', 'ON_ERROR_STOP=1'], {
    input: sql,
    stdio: 'pipe',
  });
}

interface SeedDocument {
  email: string;
  id: string;
  filename: string;
  extension: string;
  mime: string;
  uploadStatus: 'uploading' | 'uploaded' | 'failed';
  processingStatus: 'pending' | 'extracting' | 'summarizing' | 'completed' | 'failed';
}

function seedDocument(params: SeedDocument): void {
  const completedAt = params.processingStatus === 'completed' ? 'now()' : 'NULL';
  runSql(`
    INSERT INTO documents
      (id, user_id, original_filename, storage_key, mime_type, file_extension,
       file_size_bytes, sha256, upload_status, processing_status, deletion_status, completed_at)
    VALUES
      ('${params.id}',
       (SELECT id FROM users WHERE email = '${params.email}'),
       '${params.filename}',
       'users/seeded/${params.id}',
       '${params.mime}',
       '${params.extension}',
       2048,
       repeat('a', 64),
       '${params.uploadStatus}',
       '${params.processingStatus}',
       'active',
       ${completedAt});
  `);
}

function seedSummary(id: string, json: string): void {
  runSql(`
    INSERT INTO document_summaries
      (document_id, summary_jsonb, provider, model, generation_duration_ms, status)
    VALUES
      ('${id}', '${json}'::jsonb, 'openrouter', 'e2e-model', 100, 'completed');
  `);
}

async function openDetails(page: Page, filename: string): Promise<void> {
  await page.goto('/library');
  await page.getByRole('link', { name: `View details for ${filename}` }).click();
  await expect(page.getByRole('heading', { name: 'Document details' })).toBeFocused();
}

const SUMMARY_JSON =
  '{"overview":"Quarterly revenue rose across both reported quarters.",' +
  '"key_points":["Quarter one revenue","Quarter two revenue"],' +
  '"important_findings":["Quarter two grew over quarter one"],' +
  '"conclusions":["Revenue is recorded per quarter"],' +
  '"notable_details":[]}';

function noHorizontalOverflow(page: Page): Promise<boolean> {
  return page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
}

for (const viewport of [
  { name: 'desktop', width: 1440, height: 900 },
  { name: 'mobile', width: 375, height: 812 },
]) {
  test.describe(`${viewport.name} document details`, () => {
    test.beforeEach(async ({ page }) => {
      await page.setViewportSize({ width: viewport.width, height: viewport.height });
    });

    test('shows a completed document with its structured summary and a working .txt download', async ({
      page,
    }) => {
      const email = uniqueEmail(`dd-completed-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      const id = crypto.randomUUID();
      seedDocument({
        email,
        id,
        filename: 'quarterly-report.pdf',
        extension: '.pdf',
        mime: 'application/pdf',
        uploadStatus: 'uploaded',
        processingStatus: 'completed',
      });
      seedSummary(id, SUMMARY_JSON);

      await openDetails(page, 'quarterly-report.pdf');
      await expect(
        page.getByText('Quarterly revenue rose across both reported quarters.'),
      ).toBeVisible();
      await expect(page.getByText('Quarter one revenue')).toBeVisible();
      await expect(page.getByText('Quarter two grew over quarter one')).toBeVisible();
      await expect(page.getByText('Revenue is recorded per quarter')).toBeVisible();
      await expect(page.getByText('No notable details were recorded.')).toBeVisible();

      const downloadPromise = page.waitForEvent('download');
      await page.getByRole('button', { name: /Download/ }).click();
      const download = await downloadPromise;
      expect(download.suggestedFilename()).toBe('quarterly-report.txt');

      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-095/implementation/${viewport.name}/details-completed.png`,
        fullPage: true,
      });
    });

    test('shows an uploaded PDF still pending without implying active processing or a summary', async ({
      page,
    }) => {
      const email = uniqueEmail(`dd-pending-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      const id = crypto.randomUUID();
      seedDocument({
        email,
        id,
        filename: 'waiting.pdf',
        extension: '.pdf',
        mime: 'application/pdf',
        uploadStatus: 'uploaded',
        processingStatus: 'pending',
      });

      await openDetails(page, 'waiting.pdf');
      await expect(
        page.getByText('A summary will appear once processing completes.'),
      ).toBeVisible();
      await expect(page.getByRole('button', { name: /Download/ })).toBeHidden();
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-095/implementation/${viewport.name}/details-pending.png`,
        fullPage: true,
      });
    });

    test('represents a non-PDF pending document honestly', async ({ page }) => {
      const email = uniqueEmail(`dd-nonpdf-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      const id = crypto.randomUUID();
      seedDocument({
        email,
        id,
        filename: 'notes.txt',
        extension: '.txt',
        mime: 'text/plain',
        uploadStatus: 'uploaded',
        processingStatus: 'pending',
      });

      await openDetails(page, 'notes.txt');
      await expect(
        page.getByText('Processing is not available for this format in Phase 1.'),
      ).toBeVisible();
      await expect(page.getByText('A summary will appear once processing completes.')).toBeHidden();
      await page.screenshot({
        path: `../artifacts/screenshots/issue-095/implementation/${viewport.name}/details-non-pdf-pending.png`,
        fullPage: true,
      });
    });

    test('shows the safe processing failure for a failed processing job', async ({ page }) => {
      const email = uniqueEmail(`dd-failproc-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      const id = crypto.randomUUID();
      seedDocument({
        email,
        id,
        filename: 'broken.pdf',
        extension: '.pdf',
        mime: 'application/pdf',
        uploadStatus: 'uploaded',
        processingStatus: 'failed',
      });

      await openDetails(page, 'broken.pdf');
      await expect(page.getByText('Processing failed')).toBeVisible();
      await expect(page.getByText('The document could not be processed.')).toBeVisible();
      await expect(page.getByRole('button', { name: /Download/ })).toBeHidden();
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-095/implementation/${viewport.name}/details-failed-processing.png`,
        fullPage: true,
      });
    });

    test('shows the bounded upload failure for a failed upload', async ({ page }) => {
      const email = uniqueEmail(`dd-failupload-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      const id = crypto.randomUUID();
      seedDocument({
        email,
        id,
        filename: 'aborted.pdf',
        extension: '.pdf',
        mime: 'application/pdf',
        uploadStatus: 'failed',
        processingStatus: 'pending',
      });

      await openDetails(page, 'aborted.pdf');
      await expect(page.getByText('Upload failed')).toBeVisible();
      await expect(page.getByText('The file upload did not complete.')).toBeVisible();
      await page.screenshot({
        path: `../artifacts/screenshots/issue-095/implementation/${viewport.name}/details-failed-upload.png`,
        fullPage: true,
      });
    });

    test('shows a missing-summary empty state for a completed document without a summary', async ({
      page,
    }) => {
      const email = uniqueEmail(`dd-missing-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      const id = crypto.randomUUID();
      seedDocument({
        email,
        id,
        filename: 'no-summary.pdf',
        extension: '.pdf',
        mime: 'application/pdf',
        uploadStatus: 'uploaded',
        processingStatus: 'completed',
      });

      await openDetails(page, 'no-summary.pdf');
      await expect(page.getByText('No summary is available for this document yet.')).toBeVisible();
      await expect(page.getByRole('button', { name: /Download/ })).toBeHidden();
      await page.screenshot({
        path: `../artifacts/screenshots/issue-095/implementation/${viewport.name}/details-missing-summary.png`,
        fullPage: true,
      });
    });

    test('shows a terminal not-found state when the document read is refused', async ({ page }) => {
      const email = uniqueEmail(`dd-notfound-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      const id = crypto.randomUUID();
      seedDocument({
        email,
        id,
        filename: 'ghost.pdf',
        extension: '.pdf',
        mime: 'application/pdf',
        uploadStatus: 'uploaded',
        processingStatus: 'completed',
      });
      seedSummary(id, SUMMARY_JSON);

      await page.route(`**/documents/${id}`, (route) =>
        route.fulfill({
          status: 404,
          contentType: 'application/json',
          body: '{"error":"document not found"}',
        }),
      );
      await openDetails(page, 'ghost.pdf');
      await expect(page.getByText('Document not found')).toBeVisible();
      await expect(page.getByRole('link', { name: /Back to library/ })).toBeVisible();
      await expect(page.getByRole('button', { name: /Try again/ })).toBeHidden();
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-095/implementation/${viewport.name}/details-not-found.png`,
        fullPage: true,
      });
    });

    test('hides delete control while uploading and deletes a settled document with confirmation', async ({
      page,
    }) => {
      const email = uniqueEmail(`dd-delete-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);

      const uploadingId = crypto.randomUUID();
      seedDocument({
        email,
        id: uploadingId,
        filename: 'still-uploading.pdf',
        extension: '.pdf',
        mime: 'application/pdf',
        uploadStatus: 'uploading',
        processingStatus: 'pending',
      });

      await openDetails(page, 'still-uploading.pdf');
      await expect(page.getByRole('button', { name: 'Delete document' })).toBeHidden();
      expect(await noHorizontalOverflow(page)).toBe(true);

      const id = crypto.randomUUID();
      seedDocument({
        email,
        id,
        filename: 'to-delete.pdf',
        extension: '.pdf',
        mime: 'application/pdf',
        uploadStatus: 'uploaded',
        processingStatus: 'completed',
      });
      seedSummary(id, SUMMARY_JSON);

      await openDetails(page, 'to-delete.pdf');
      const deleteButton = page.getByRole('button', { name: 'Delete document' });
      await expect(deleteButton).toBeVisible();
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-116/implementation/${viewport.name}/details-active-delete.png`,
        fullPage: true,
      });

      let deleteCalls = 0;
      const recordedHeaders: Array<{ version: string | null; csrf: string | null }> = [];
      page.on('request', (request) => {
        if (request.method() === 'DELETE' && request.url().endsWith(`/documents/${id}`)) {
          deleteCalls += 1;
          recordedHeaders.push({
            version: request.headers()['api-version'] ?? null,
            csrf: request.headers()['x-csrf-token'] ?? null,
          });
        }
      });

      await deleteButton.focus();
      await page.keyboard.press('Enter');
      const dialog = page.getByRole('dialog', { name: 'Delete document?' });
      await expect(dialog).toBeVisible();
      await expect(dialog).toContainText('to-delete.pdf');
      await expect(dialog).toContainText('permanently deleted');
      await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeFocused();
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-116/implementation/${viewport.name}/delete-confirm.png`,
        fullPage: true,
      });

      await page.keyboard.press('Escape');
      await expect(dialog).toBeHidden();
      await expect(deleteButton).toBeFocused();
      expect(deleteCalls).toBe(0);

      await deleteButton.click();
      await expect(dialog).toBeVisible();
      await dialog.getByRole('button', { name: 'Cancel' }).click();
      await expect(dialog).toBeHidden();
      expect(deleteCalls).toBe(0);

      await page.route(`**/documents/${id}`, async (route) => {
        if (route.request().method() === 'DELETE') {
          await route.fulfill({
            status: 500,
            contentType: 'application/json',
            body: '{"error":"internal failure detail"}',
          });
          return;
        }
        await route.continue();
      });

      await deleteButton.click();
      await dialog.getByRole('button', { name: 'Delete permanently' }).click();
      await expect(page.getByRole('alert')).toContainText(
        'The server could not complete the request. Please try again later.',
      );
      await expect(page.getByRole('alert')).not.toContainText('internal failure detail');
      await expect(page.locator('header p', { hasText: 'to-delete.pdf' })).toBeVisible();
      await expect(page.getByText('scheduled for deletion')).toBeHidden();
      await expect(deleteButton).toBeEnabled();
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-116/implementation/${viewport.name}/delete-error.png`,
        fullPage: true,
      });

      await page.unroute(`**/documents/${id}`);
      const beforeRealDelete = deleteCalls;

      await deleteButton.click();
      await expect(dialog).toBeVisible();
      await dialog.getByRole('button', { name: 'Delete permanently' }).click();

      await expect(
        page.getByText('This document is scheduled for deletion and will be removed shortly.'),
      ).toBeVisible();
      await expect(page.getByRole('button', { name: 'Delete document' })).toBeHidden();
      expect(deleteCalls).toBe(beforeRealDelete + 1);
      expect(recordedHeaders.at(-1)?.version).toBe('1');
      expect(recordedHeaders.at(-1)?.csrf).toBeTruthy();
      expect(await noHorizontalOverflow(page)).toBe(true);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-116/implementation/${viewport.name}/details-deleting.png`,
        fullPage: true,
      });

      await page.getByRole('link', { name: /Back to library/ }).click();
      await expect(page.getByRole('heading', { name: 'Document library' })).toBeVisible();
      await expect(page.getByRole('link', { name: 'View details for to-delete.pdf' })).toBeHidden();
    });
  });
}
