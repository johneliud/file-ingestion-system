import { expect, test } from 'playwright/test';

import { loginUser, recordApiRequests, registerUser, uniqueEmail } from './helpers';

/**
 * Security verification of the shipped authentication surface. Everything here is observed from
 * the browser: cookie attributes, client-side storage, request headers and network traffic.
 */

test('issues a host-only, HttpOnly, Secure, SameSite=Lax session cookie', async ({
  page,
  context,
}) => {
  const email = uniqueEmail('cookie-attributes');
  await registerUser(page, email);
  await loginUser(page, email);

  const cookies = await context.cookies();
  const session = cookies.find((cookie) => cookie.name === '__Host-session');
  expect(session).toBeDefined();
  if (session === undefined) {
    return;
  }

  expect(session.httpOnly).toBe(true);
  expect(session.secure).toBe(true);
  expect(session.sameSite).toBe('Lax');
  expect(session.path).toBe('/');
  // The __Host- prefix pins the cookie to the current host with no domain attribute.
  expect(session.domain).toBe('127.0.0.1');

  // Interim CSRF posture: cookie attributes only, no token anywhere client-side.
  expect(cookies.map((cookie) => cookie.name)).toEqual(['__Host-session']);
});

test('keeps every session credential out of browser storage', async ({ page }) => {
  const email = uniqueEmail('no-storage');
  await registerUser(page, email);
  await loginUser(page, email);

  const readStorage = () =>
    page.evaluate(() => ({
      local: Object.keys(window.localStorage),
      session: Object.keys(window.sessionStorage),
    }));

  expect(await readStorage()).toEqual({ local: [], session: [] });

  await page.reload();
  await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
  expect(await readStorage()).toEqual({ local: [], session: [] });

  // The only place a credential lives is the HttpOnly cookie the proxy set.
  const pageContent = await page.content();
  expect(pageContent).not.toContain('__Host-session=');
});

test('versions every application request and never calls health', async ({ page }) => {
  const requests = recordApiRequests(page);
  const email = uniqueEmail('version-header');
  await registerUser(page, email);
  await loginUser(page, email);
  await page.reload();

  expect(requests.length).toBeGreaterThan(0);
  for (const request of requests) {
    expect(request.url).toContain('/auth/');
    expect(request.versionHeader).toBe('1');
  }
  // The application never requests the health endpoints, which are exempt from the header.
  expect(requests.filter((request) => request.url.includes('/health'))).toHaveLength(0);
});

test('revalidates the session against the server after a reload and after cross-tab events', async ({
  page,
  context,
}) => {
  const email = uniqueEmail('revalidation');
  await registerUser(page, email);
  await loginUser(page, email);

  // Reload: the guard asks the server again instead of trusting anything held client-side.
  const reloadRequests = recordApiRequests(page);
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
  expect(
    reloadRequests.filter(
      (request) => request.url.endsWith('/auth/users/me') && request.method === 'GET',
    ),
  ).not.toHaveLength(0);

  // Cross-tab: an announcement from another tab makes this tab hit the network without a reload.
  const tabB = await context.newPage();
  await tabB.goto('/dashboard');
  await expect(tabB.getByText(email)).toBeVisible();

  const tabBRequests = recordApiRequests(tabB);
  await page.getByRole('button', { name: 'Sign out' }).click();
  await expect(tabB.getByText('Your session has ended.')).toBeVisible();

  const identityCalls = tabBRequests.filter((request) => request.url.endsWith('/auth/users/me'));
  expect(identityCalls).not.toHaveLength(0);

  // No credential ever travels through the cross-tab channel or the address bar.
  const tabBUrl = new URL(tabB.url());
  expect([...tabBUrl.searchParams.keys()]).toEqual([]);
  const tabBStorage = await tabB.evaluate(() => ({
    local: Object.keys(window.localStorage),
    session: Object.keys(window.sessionStorage),
  }));
  expect(tabBStorage).toEqual({ local: [], session: [] });
});
