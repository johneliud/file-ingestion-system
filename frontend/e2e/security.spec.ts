import { expect, test } from 'playwright/test';

import { loginUser, readCsrfToken, recordApiRequests, registerUser, uniqueEmail } from './helpers';

/** Shipped authentication surface observed from the browser: cookies, storage, headers, traffic. */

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

  // The synchronizer token travels in memory and in a request header, never in a cookie.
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

test('carries the synchronizer token on the state-changing requests a session covers', async ({
  page,
}) => {
  const requests = recordApiRequests(page);
  const email = uniqueEmail('csrf-token');
  await registerUser(page, email);
  await loginUser(page, email);
  await page.getByRole('button', { name: 'Sign out' }).click();
  await page.waitForURL(/\/login/);

  // Registration and sign-in run before a session exists, so the backend guards them by Origin instead.
  for (const request of requests.filter(
    (request) => request.url.endsWith('/auth/users') || request.url.endsWith('/auth/sessions'),
  )) {
    expect(request.csrfHeader).toBeNull();
  }

  // Sign-out runs inside the session, so it carries the token the server issued for that session.
  const signedOut = requests.filter((request) => request.url.endsWith('/auth/sessions/current'));
  expect(signedOut).not.toHaveLength(0);
  for (const request of signedOut) {
    expect(request.method).toBe('DELETE');
    expect(request.csrfHeader).not.toBeNull();
    expect((request.csrfHeader ?? '').length).toBeGreaterThan(0);
  }

  // The token comes from GET /auth/csrf, which the application asks for once the server confirms a session.
  expect(requests.filter((request) => request.url.endsWith('/auth/csrf'))).not.toHaveLength(0);
});

test('rejects a state-changing request that carries no token and accepts one that does', async ({
  page,
}) => {
  const email = uniqueEmail('csrf-enforcement');
  await registerUser(page, email);
  await loginUser(page, email);

  // A request the application did not build: the same session cookie, no synchronizer token.
  const withoutToken = await page.request.delete('/auth/sessions/current', {
    headers: { 'API-Version': '1' },
  });
  expect(withoutToken.status()).toBe(403);
  expect(await withoutToken.json()).toEqual({ error: 'request rejected' });

  // The token is fetched exactly as the application fetches it, through the same proxy.
  const token = await readCsrfToken(page);
  const withToken = await page.request.delete('/auth/sessions/current', {
    headers: { 'API-Version': '1', 'X-CSRF-Token': token },
  });
  expect(withToken.status()).toBe(204);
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
