import { expect, test } from 'playwright/test';

import {
  expireUserSessions,
  loginUser,
  recordApiRequests,
  registerUser,
  uniqueEmail,
} from './helpers';

/** Browser-level authentication flows against the real backend; nothing is mocked. */

test('registers an account, then signs in with the same credentials', async ({ page }) => {
  const email = uniqueEmail('register-login');

  await registerUser(page, email);

  // Registration ends on the sign-in screen: the backend does not sign the user in.
  await expect(page).toHaveURL(/\/login\?registered=/);
  await expect(page.getByText(`Account created for ${email}`)).toBeVisible();
  // The notification closes itself after three seconds, so the screen ends up quiet again.
  await expect(page.getByRole('status')).toBeHidden({ timeout: 5000 });

  await loginUser(page, email);

  await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
  // Identity details belong to the session, not to the dashboard surface.
  await expect(page.getByText(email)).toHaveCount(0);
  await expect(page.getByText('User ID')).toHaveCount(0);
  await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
});

test('answers a wrong password and an unknown email with the same message', async ({ page }) => {
  const email = uniqueEmail('invalid-credentials');
  await registerUser(page, email);

  await page.goto('/login');
  await page.getByLabel('Email address').fill(email);
  await page.getByLabel('Password', { exact: true }).fill('a-wrong-password-entirely');
  await page.getByRole('button', { name: 'Sign in' }).click();

  await expect(page.getByRole('alert')).toHaveText('Incorrect email or password.');
  await expect(page).toHaveURL(/\/login/);

  const unknownEmail = uniqueEmail('unknown-email');
  await page.getByLabel('Email address').fill(unknownEmail);
  await page.getByLabel('Password', { exact: true }).fill('a-wrong-password-entirely');
  await page.getByRole('button', { name: 'Sign in' }).click();

  // No enumeration difference: identical wording for both failures.
  await expect(page.getByRole('alert')).toHaveText('Incorrect email or password.');
  await expect(page).toHaveURL(/\/login/);
});

test('refuses a duplicate registration case-insensitively', async ({ page }) => {
  const email = uniqueEmail('duplicate');
  await registerUser(page, email);

  // Registration ends on the sign-in screen, so the second attempt starts from the form again.
  await page.goto('/register');
  // The users table enforces uniqueness on LOWER(email), so a case variant is the same account.
  await page.getByLabel('Email address').fill(email.toUpperCase());
  await page.getByLabel('Password', { exact: true }).fill('e2e-correct-horse-battery');
  await page.getByRole('button', { name: 'Create account' }).click();

  await expect(page.getByRole('alert')).toHaveText('email already exists');
  await expect(page).toHaveURL(/\/register/);
});

test('sends an unauthenticated visitor to sign-in and honours the return URL', async ({ page }) => {
  const email = uniqueEmail('protected-route');
  await registerUser(page, email);

  await page.goto('/dashboard');
  await page.waitForURL(/\/login\?returnUrl=%2Fdashboard/);

  await page.getByLabel('Email address').fill(email);
  await page.getByLabel('Password', { exact: true }).fill('e2e-correct-horse-battery');
  await page.getByRole('button', { name: 'Sign in' }).click();

  await expect(page).toHaveURL(/\/dashboard$/);
  await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
});

test('stays signed in across a reload', async ({ page }) => {
  const email = uniqueEmail('reload');
  await registerUser(page, email);
  await loginUser(page, email);

  await page.reload();

  // The server-managed session cookie is what survives; nothing is stored in the browser.
  await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
  await expect(page).toHaveURL(/\/dashboard/);
});

test('signs out and stops the cookie from authenticating', async ({ page }) => {
  const email = uniqueEmail('logout');
  await registerUser(page, email);
  await loginUser(page, email);

  await page.getByRole('button', { name: 'Sign out' }).click();
  await page.waitForURL(/\/login/);

  await page.goto('/dashboard');
  // The revoked session no longer authenticates, so the guard sends the visitor back to sign-in.
  await page.waitForURL(/\/login\?returnUrl=%2Fdashboard/);
});

test('signs out with the synchronizer token the server issued for the session', async ({
  page,
}) => {
  const requests = recordApiRequests(page);
  const email = uniqueEmail('logout-token');
  await registerUser(page, email);
  await loginUser(page, email);

  await page.getByRole('button', { name: 'Sign out' }).click();
  await page.waitForURL(/\/login/);

  const signedOut = requests.filter((request) => request.url.endsWith('/auth/sessions/current'));
  expect(signedOut).not.toHaveLength(0);
  for (const request of signedOut) {
    expect(request.method).toBe('DELETE');
    // The token rides in a header only: it is never written to browser storage.
    expect(request.csrfHeader).not.toBeNull();
    expect((request.csrfHeader ?? '').length).toBeGreaterThan(0);
  }

  // Registration and sign-in run before a session exists, so the backend guards them by Origin instead.
  for (const request of requests.filter(
    (request) => request.url.endsWith('/auth/users') || request.url.endsWith('/auth/sessions'),
  )) {
    expect(request.csrfHeader).toBeNull();
  }

  // The session is genuinely gone: the cookie the token protected no longer authenticates.
  await page.goto('/dashboard');
  await page.waitForURL(/\/login\?returnUrl=%2Fdashboard/);
});

test('mirrors sign-in and sign-out across tabs of the same browser', async ({ page, context }) => {
  const tabA = page;
  const tabB = await context.newPage();
  const email = uniqueEmail('cross-tab');
  await registerUser(tabA, email);
  await loginUser(tabA, email);

  // Tab B opens the protected page and finds the session the server already knows about.
  await tabB.goto('/dashboard');
  await expect(tabB.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
  await expect(tabB.getByRole('navigation', { name: 'Main' })).toBeVisible();

  // Signing out in tab A reaches the open tab B through the cross-tab announcement alone: the server's 401 surfaces as the session-expired notice.
  await tabA.getByRole('button', { name: 'Sign out' }).click();
  await tabA.waitForURL(/\/login/);
  await expect(tabB.getByText('Your session has ended.')).toBeVisible();
  await expect(tabB.getByRole('navigation', { name: 'Main' })).toBeHidden();

  // Signing in again is mirrored the same way, without tab B reloading.
  await tabA.goto('/login');
  await tabA.getByLabel('Email address').fill(email);
  await tabA.getByLabel('Password', { exact: true }).fill('e2e-correct-horse-battery');
  await tabA.getByRole('button', { name: 'Sign in' }).click();
  await tabA.waitForURL(/\/dashboard/);
  await expect(tabB.getByRole('navigation', { name: 'Main' })).toBeVisible();
});

test('treats a session the server expired as unauthenticated', async ({ page }) => {
  const email = uniqueEmail('expiry');
  await registerUser(page, email);
  await loginUser(page, email);

  // Genuine backend expiry: the row's expires_at moves into the past in the test database.
  expireUserSessions(email);

  await page.goto('/dashboard');
  await page.waitForURL(/\/login\?returnUrl=%2Fdashboard/);
});

test('reports an unreachable server without dropping the known identity', async ({ page }) => {
  const email = uniqueEmail('unreachable');
  await registerUser(page, email);
  await loginUser(page, email);

  // Transport-level fault injection: the session endpoint is cut at the network layer.
  await page.route('**/auth/users/me', (route) => route.abort());
  await page.evaluate(() => {
    // Simulates the tab regaining focus, the application's own revalidation trigger.
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true });
    document.dispatchEvent(new Event('visibilitychange'));
  });

  await expect(page.getByRole('alert')).toHaveText(
    'Cannot reach the server. Check your connection and try again.',
  );
  // The server never said the session was gone, so the confirmed session's navigation stays on screen.
  await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
});
