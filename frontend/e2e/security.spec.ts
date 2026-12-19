import { expect, test } from 'playwright/test';

import { loginUser, readCsrfToken, recordApiRequests, registerUser, uniqueEmail } from './helpers';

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
  expect(session.domain).toBe('127.0.0.1');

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

  for (const request of requests.filter(
    (request) => request.url.endsWith('/auth/users') || request.url.endsWith('/auth/sessions'),
  )) {
    expect(request.csrfHeader).toBeNull();
  }

  const signedOut = requests.filter((request) => request.url.endsWith('/auth/sessions/current'));
  expect(signedOut).not.toHaveLength(0);
  for (const request of signedOut) {
    expect(request.method).toBe('DELETE');
    expect(request.csrfHeader).not.toBeNull();
    expect((request.csrfHeader ?? '').length).toBeGreaterThan(0);
  }

  expect(requests.filter((request) => request.url.endsWith('/auth/csrf'))).not.toHaveLength(0);
});

test('rejects a state-changing request that carries no token and accepts one that does', async ({
  page,
}) => {
  const email = uniqueEmail('csrf-enforcement');
  await registerUser(page, email);
  await loginUser(page, email);

  const withoutToken = await page.request.delete('/auth/sessions/current', {
    headers: { 'API-Version': '1' },
  });
  expect(withoutToken.status()).toBe(403);
  expect(await withoutToken.json()).toEqual({ error: 'request rejected' });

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

  const reloadRequests = recordApiRequests(page);
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
  expect(
    reloadRequests.filter(
      (request) => request.url.endsWith('/auth/users/me') && request.method === 'GET',
    ),
  ).not.toHaveLength(0);

  const tabB = await context.newPage();
  await tabB.goto('/dashboard');
  await expect(tabB.getByRole('heading', { name: 'Dashboard' })).toBeVisible();

  const tabBRequests = recordApiRequests(tabB);
  await page.getByRole('button', { name: 'Sign out' }).click();
  await expect(tabB.getByText('Your session has ended.')).toBeVisible();

  const identityCalls = tabBRequests.filter((request) => request.url.endsWith('/auth/users/me'));
  expect(identityCalls).not.toHaveLength(0);

  const tabBUrl = new URL(tabB.url());
  expect([...tabBUrl.searchParams.keys()]).toEqual([]);
  const tabBStorage = await tabB.evaluate(() => ({
    local: Object.keys(window.localStorage),
    session: Object.keys(window.sessionStorage),
  }));
  expect(tabBStorage).toEqual({ local: [], session: [] });
});
