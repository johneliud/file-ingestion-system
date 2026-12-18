import { expect, test, type Page } from 'playwright/test';

import { execFileSync } from 'node:child_process';

import { loginUser, registerUser, testDatabaseUrl, uniqueEmail } from './helpers';

/** End-to-end coverage of the document detail page driven by the real backend; nothing is stubbed. */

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

/** Reaches detail through the library the way a user does: the proxy forwards a top-level GET otherwise. */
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
      // An empty array still renders its own empty state.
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

      // The backend answers a missing or unowned document with the same 404, so the state is forced here.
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
  });
}
