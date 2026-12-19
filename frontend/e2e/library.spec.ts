import { expect, test } from 'playwright/test';

import { execFileSync } from 'node:child_process';

import { loginUser, registerUser, testDatabaseUrl, uniqueEmail } from './helpers';

const PDF_BUFFER = Buffer.from(
  '%PDF-1.7\n' +
    '1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n' +
    'xref\n0 2\ntrailer<</Size 2/Root 1 0 R>>\n' +
    'startxref\n123\n%%EOF\n',
);

for (const viewport of [
  { name: 'desktop', width: 1440, height: 900 },
  { name: 'mobile', width: 375, height: 812 },
]) {
  test.describe(`${viewport.name} dashboard and library`, () => {
    test.beforeEach(async ({ page }) => {
      await page.setViewportSize({ width: viewport.width, height: viewport.height });
    });

    test('shows the empty library and dashboard upload entry point', async ({ page }) => {
      const email = uniqueEmail(`library-empty-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);

      await expect(page.getByText('Total documents')).toBeVisible();
      await expect(page.getByRole('link', { name: /Open document library/ })).toBeVisible();

      await page.getByRole('link', { name: 'Library', exact: true }).click();
      await expect(page.getByRole('heading', { name: 'Document library' })).toBeFocused();
      await expect(page.getByRole('heading', { name: 'No documents yet' })).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      await page.screenshot({
        path: `../artifacts/screenshots/issue-094/implementation/${viewport.name}/library-empty.png`,
        fullPage: true,
      });
    });

    test('lists an uploaded document and opens document details', async ({ page }) => {
      const email = uniqueEmail(`library-populated-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);

      await page.getByLabel('PDF file').setInputFiles({
        name: 'issue-094.pdf',
        mimeType: 'application/pdf',
        buffer: PDF_BUFFER,
      });
      await page.getByRole('button', { name: 'Upload PDF' }).click();
      // The live update status line is a second status region, so the notice is read from its own.
      await expect(page.locator('app-notifications').getByRole('status')).toContainText(
        'uploaded successfully',
      );
      await expect(page.getByText('Total documents')).toBeVisible();
      await page.screenshot({
        path: `../artifacts/screenshots/issue-094/implementation/${viewport.name}/dashboard-populated.png`,
        fullPage: true,
      });

      await page.getByRole('link', { name: /Open document library/ }).click();
      const filename =
        viewport.name === 'desktop'
          ? page.getByRole('cell', { name: 'issue-094.pdf', exact: true })
          : page.getByRole('list').getByText('issue-094.pdf', { exact: true });
      const format =
        viewport.name === 'desktop'
          ? page.getByRole('cell', { name: '.PDF', exact: true })
          : page.getByRole('list').getByText('.PDF', { exact: true });
      await expect(filename).toBeVisible();
      await expect(format).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      await page.screenshot({
        path: `../artifacts/screenshots/issue-094/implementation/${viewport.name}/library-populated.png`,
        fullPage: true,
      });

      await page.getByRole('link', { name: 'View details for issue-094.pdf' }).click();
      await expect(page.getByRole('heading', { name: 'Document details' })).toBeFocused();
      await expect(page.getByText('issue-094.pdf').first()).toBeVisible();
      // With no worker running in e2e, the uploaded PDF stays pending, so details state that plainly.
      await expect(
        page.getByText('A summary will appear once processing completes.'),
      ).toBeVisible();
      await expect(page.getByRole('button', { name: /Download/ })).toBeHidden();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      await page.screenshot({
        path: `../artifacts/screenshots/issue-095/implementation/${viewport.name}/document-details-pending.png`,
        fullPage: true,
      });
    });

    test('shows a seeded non-PDF pending document without implying processing', async ({
      page,
    }) => {
      const email = uniqueEmail(`library-non-pdf-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);

      execFileSync('psql', [testDatabaseUrl(), '-v', `email=${email}`], {
        input: `INSERT INTO documents
           (user_id, original_filename, storage_key, mime_type, file_extension,
            file_size_bytes, sha256, upload_status, processing_status, deletion_status)
           VALUES ((SELECT id FROM users WHERE email = :'email'), 'seeded-notes.txt',
                   'users/seeded/' || gen_random_uuid()::text, 'text/plain', '.txt',
                   2048, repeat('b', 64), 'uploaded', 'pending', 'active')`,
        stdio: 'pipe',
      });

      await page.getByRole('link', { name: 'Library', exact: true }).click();
      const seeded =
        viewport.name === 'desktop'
          ? page.getByRole('cell', { name: 'seeded-notes.txt', exact: true })
          : page.getByRole('list').getByText('seeded-notes.txt', { exact: true });
      const note =
        viewport.name === 'desktop'
          ? page.getByRole('cell', { name: /Processing not available for this format/ })
          : page
              .getByRole('list')
              .getByText('Processing not available for this format in Phase 1.');
      await expect(seeded).toBeVisible();
      await expect(note).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      await page.screenshot({
        path: `../artifacts/screenshots/issue-094/implementation/${viewport.name}/library-non-pdf-pending.png`,
        fullPage: true,
      });
    });

    test('shows a seeded failed-upload document with its bounded message', async ({ page }) => {
      const email = uniqueEmail(`failed-upload-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);

      execFileSync('psql', [testDatabaseUrl(), '-v', `email=${email}`], {
        input: `INSERT INTO documents
           (user_id, original_filename, storage_key, mime_type, file_extension,
            file_size_bytes, sha256, upload_status, processing_status, deletion_status)
           VALUES ((SELECT id FROM users WHERE email = :'email'), 'seeded-failed.pdf',
                   'users/seeded/' || gen_random_uuid()::text, 'application/pdf', '.pdf',
                   2048, repeat('c', 64), 'failed', 'pending', 'active')`,
        stdio: 'pipe',
      });

      await page.getByRole('link', { name: 'Library', exact: true }).click();
      const seeded =
        viewport.name === 'desktop'
          ? page.getByRole('cell', { name: 'seeded-failed.pdf', exact: true })
          : page.getByRole('list').getByText('seeded-failed.pdf', { exact: true });
      const note =
        viewport.name === 'desktop'
          ? page.getByRole('cell', { name: 'The file upload did not complete.' })
          : page.getByRole('list').getByText('The file upload did not complete.');
      await expect(seeded).toBeVisible();
      await expect(note).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      await page.screenshot({
        path: `../artifacts/screenshots/issue-094/implementation/${viewport.name}/library-failed-upload.png`,
        fullPage: true,
      });
    });

    test('retries the library load after a failed request', async ({ page }) => {
      const email = uniqueEmail(`library-error-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);

      await page.route('**/documents', async (route) => {
        if (route.request().method() === 'GET') {
          await new Promise((resolve) => setTimeout(resolve, 2000));
          await route.abort();
        } else {
          await route.continue();
        }
      });
      await page.getByRole('link', { name: 'Library', exact: true }).click();

      await expect(page.getByText('Loading your documents…')).toBeVisible();
      await page.screenshot({
        path: `../artifacts/screenshots/issue-094/implementation/${viewport.name}/library-loading.png`,
        fullPage: true,
      });
      await expect(page.getByText('Could not load documents')).toBeVisible();
      await page.screenshot({
        path: `../artifacts/screenshots/issue-094/implementation/${viewport.name}/library-error.png`,
        fullPage: true,
      });

      await page.unroute('**/documents');
      await page.getByRole('button', { name: 'Try again' }).click();
      await expect(page.getByRole('heading', { name: 'No documents yet' })).toBeVisible();
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
    });
  });
}
