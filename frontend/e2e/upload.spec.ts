import { expect, test } from 'playwright/test';

import { expireUserSessions, loginUser, registerUser, uniqueEmail } from './helpers';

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
  test.describe(`${viewport.name} document upload`, () => {
    test.beforeEach(async ({ page }) => {
      await page.setViewportSize({ width: viewport.width, height: viewport.height });
    });

    test('uploads a PDF with keyboard submission and refreshes documents', async ({ page }) => {
      const email = uniqueEmail(`upload-success-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);

      const fileInput = page.getByLabel('PDF file');
      await expect(fileInput).toHaveAttribute('accept', '.pdf,application/pdf');
      await fileInput.focus();
      await expect(fileInput).toBeFocused();
      await fileInput.setInputFiles({
        name: 'issue-093.pdf',
        mimeType: 'application/pdf',
        buffer: PDF_BUFFER,
      });
      await page.keyboard.press('Tab');
      await expect(page.getByRole('button', { name: 'Upload PDF' })).toBeFocused();

      const uploaded = page.waitForResponse(
        (response) =>
          response.url().endsWith('/documents') &&
          response.request().method() === 'POST' &&
          response.status() === 201,
      );
      const refreshed = page.waitForResponse(
        (response) =>
          response.url().endsWith('/documents') &&
          response.request().method() === 'GET' &&
          response.status() === 200,
      );
      await page.keyboard.press('Enter');
      const uploadResponse = await uploaded;
      expect(uploadResponse.request().headers()['api-version']).toBe('1');
      expect(uploadResponse.request().headers()['x-csrf-token']).toBeTruthy();
      await refreshed;

      // The live update status line is a second status region, so the notice is read from its own.
      await expect(page.locator('app-notifications').getByRole('status')).toHaveText(
        'issue-093.pdf uploaded successfully. Processing starts next.',
      );
      await expect(page.getByRole('button', { name: 'Upload PDF' })).toBeEnabled();
      const eventStream = await page.evaluate(async () => {
        const controller = new AbortController();
        const response = await fetch('/documents/events', {
          credentials: 'include',
          headers: { 'API-Version': '1' },
          signal: controller.signal,
        });
        const stream = {
          status: response.status,
          contentType: response.headers.get('Content-Type'),
        };
        controller.abort();
        return stream;
      });
      expect(eventStream.status).toBe(200);
      expect(eventStream.contentType).toContain('text/event-stream');
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      await page.screenshot({
        path: `../artifacts/screenshots/issue-093/implementation/${viewport.name}/upload-success.png`,
        fullPage: true,
      });
    });

    test('rejects a non-PDF selection with an associated error', async ({ page }) => {
      const email = uniqueEmail(`upload-non-pdf-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);

      const fileInput = page.getByLabel('PDF file');
      await fileInput.setInputFiles({
        name: 'notes.txt',
        mimeType: 'text/plain',
        buffer: Buffer.from('not a PDF'),
      });

      const error = page.getByRole('alert');
      await expect(error).toHaveText(
        'Only PDF files are supported. Choose a file with a .pdf extension.',
      );
      await expect(fileInput).toHaveAttribute('aria-invalid', 'true');
      await expect(fileInput).toHaveAttribute('aria-describedby', /document-file-error/);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      await page.screenshot({
        path: `../artifacts/screenshots/issue-093/implementation/${viewport.name}/non-pdf.png`,
        fullPage: true,
      });
    });

    test('rejects an oversized PDF before transfer', async ({ page }) => {
      const email = uniqueEmail(`upload-oversized-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      let postCount = 0;
      page.on('request', (request) => {
        if (request.url().endsWith('/documents') && request.method() === 'POST') {
          postCount += 1;
        }
      });

      await page.getByLabel('PDF file').setInputFiles({
        name: 'oversized.pdf',
        mimeType: 'application/pdf',
        buffer: Buffer.alloc(25 * 1024 * 1024 + 1),
      });

      await expect(page.getByRole('alert')).toHaveText(
        'This file is larger than 25 MB. Choose a smaller PDF.',
      );
      expect(postCount).toBe(0);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      await page.screenshot({
        path: `../artifacts/screenshots/issue-093/implementation/${viewport.name}/oversized.png`,
        fullPage: true,
      });
    });

    test('preserves session-expiry feedback when an upload returns 401', async ({ page }) => {
      const email = uniqueEmail(`upload-session-${viewport.name}`);
      await registerUser(page, email);
      await loginUser(page, email);
      await page.getByLabel('PDF file').setInputFiles({
        name: 'session.pdf',
        mimeType: 'application/pdf',
        buffer: PDF_BUFFER,
      });
      expireUserSessions(email);

      await page.getByRole('button', { name: 'Upload PDF' }).click();

      await expect(page.locator('app-notifications').getByRole('status')).toHaveText(
        'Your session has expired. Please sign in again.',
      );
      await expect(page.getByText('Your session has ended.')).toBeVisible();
      await expect(page.getByRole('link', { name: 'Sign in again' })).toBeVisible();
      await expect(page.getByLabel('PDF file')).toHaveCount(0);
      expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(
        true,
      );
      await page.screenshot({
        path: `../artifacts/screenshots/issue-093/implementation/${viewport.name}/session-expired.png`,
        fullPage: true,
      });
    });
  });
}
