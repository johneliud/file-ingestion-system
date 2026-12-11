import { expect, type Page } from 'playwright/test';
import { execFileSync } from 'node:child_process';

/** Shared end-to-end helpers driving the real UI against the real backend; nothing is stubbed. */

/** Satisfies the backend password policy (at least 15 characters) without being a real secret. */
export const TEST_PASSWORD = 'e2e-correct-horse-battery';

/** Every run registers fresh accounts, so the suite stays re-runnable against the same test database. */
export function uniqueEmail(label: string): string {
  return `${label}-${crypto.randomUUID()}@example.com`;
}

export async function registerUser(page: Page, email: string): Promise<void> {
  await page.goto('/register');
  await page.getByLabel('Email address').fill(email);
  await page.getByLabel('Password', { exact: true }).fill(TEST_PASSWORD);
  await page.getByRole('button', { name: 'Create account' }).click();
  // The backend does not sign the user in, so registration ends on the sign-in screen.
  await page.waitForURL(/\/login\?registered=/);
}

export async function loginUser(page: Page, email: string): Promise<void> {
  await page.goto('/login');
  await page.getByLabel('Email address').fill(email);
  await page.getByLabel('Password', { exact: true }).fill(TEST_PASSWORD);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await page.waitForURL(/\/dashboard/);
  await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
}

/** The dev-process environment variable the Playwright config also reads. */
export function testDatabaseUrl(): string {
  return process.env.TEST_DATABASE_URL ?? process.env.DATABASE_URL ?? '';
}

/** Expiry is produced server-side by moving expires_at into the past, never faked client-side. */
export function expireUserSessions(email: string): void {
  execFileSync('psql', [testDatabaseUrl(), '-v', `email=${email}`], {
    // psql interpolates :'email' only from standard input, and it quotes the value properly.
    input: `UPDATE sessions SET expires_at = now() - interval '1 minute'
       WHERE user_id = (SELECT id FROM users WHERE email = :'email') AND revoked_at IS NULL`,
    stdio: 'pipe',
  });
}

/** One recorded application request, captured at the network layer before the proxy forwards it. */
export interface RecordedRequest {
  readonly url: string;
  readonly method: string;
  readonly versionHeader: string | null;
  readonly csrfHeader: string | null;
}

/** Records every application API request (and any health request) the page makes. */
export function recordApiRequests(page: Page): RecordedRequest[] {
  const requests: RecordedRequest[] = [];
  page.on('request', (request) => {
    const url = request.url();
    if (!url.includes('/auth/') && !url.includes('/health')) {
      return;
    }
    requests.push({
      url,
      method: request.method(),
      versionHeader: request.headers()['api-version'] ?? null,
      csrfHeader: request.headers()['x-csrf-token'] ?? null,
    });
  });
  return requests;
}

/** Fetches the synchronizer token the way the application does: through the same proxy, versioned. */
export async function readCsrfToken(page: Page): Promise<string> {
  const issued = await page.request.get('/auth/csrf', { headers: { 'API-Version': '1' } });
  expect(issued.ok()).toBe(true);

  const body = (await issued.json()) as { csrf_token?: unknown };
  const token = body.csrf_token;
  if (typeof token !== 'string' || token.length === 0) {
    throw new Error('the server did not issue a synchronizer token');
  }
  return token;
}

function channelValues(color: string): [number, number, number] {
  const match = color.match(/rgba?\(([^)]+)\)/);
  if (match === null) {
    throw new Error(`unsupported color value: ${color}`);
  }
  const [red, green, blue] = match[1].split(',').map((part) => Number.parseFloat(part.trim()));
  return [red, green, blue];
}

/** WCAG 2.2 relative-luminance contrast ratio between two computed `rgb()` colors. */
export function contrastRatio(foreground: string, background: string): number {
  const luminance = (color: string): number => {
    const [red, green, blue] = channelValues(color).map((channel) => {
      const value = channel / 255;
      return value <= 0.03928 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * red + 0.7152 * green + 0.0722 * blue;
  };
  const [lighter, darker] = [luminance(foreground), luminance(background)].sort((a, b) => b - a);
  return (lighter + 0.05) / (darker + 0.05);
}
