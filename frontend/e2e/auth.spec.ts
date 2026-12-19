import { expect, test } from 'playwright/test';

import {
  expireUserSessions,
  loginUser,
  recordApiRequests,
  registerUser,
  uniqueEmail,
} from './helpers';

test('registers an account, then signs in with the same credentials', async ({ page }) => {
  const email = uniqueEmail('register-login');

  await registerUser(page, email);

  await expect(page).toHaveURL(/\/login\?registered=/);
  await expect(page.getByText(`Account created for ${email}`)).toBeVisible();
  await expect(page.getByRole('status')).toBeHidden({ timeout: 5000 });

  await loginUser(page, email);

  await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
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

  await expect(page.getByRole('alert')).toHaveText('Incorrect email or password.');
  await expect(page).toHaveURL(/\/login/);
});

test('refuses a duplicate registration case-insensitively', async ({ page }) => {
  const email = uniqueEmail('duplicate');
  await registerUser(page, email);

  await page.goto('/register');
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
    expect(request.csrfHeader).not.toBeNull();
    expect((request.csrfHeader ?? '').length).toBeGreaterThan(0);
  }

  for (const request of requests.filter(
    (request) => request.url.endsWith('/auth/users') || request.url.endsWith('/auth/sessions'),
  )) {
    expect(request.csrfHeader).toBeNull();
  }

  await page.goto('/dashboard');
  await page.waitForURL(/\/login\?returnUrl=%2Fdashboard/);
});

test('mirrors sign-in and sign-out across tabs of the same browser', async ({ page, context }) => {
  const tabA = page;
  const tabB = await context.newPage();
  const email = uniqueEmail('cross-tab');
  await registerUser(tabA, email);
  await loginUser(tabA, email);

  await tabB.goto('/dashboard');
  await expect(tabB.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
  await expect(tabB.getByRole('navigation', { name: 'Main' })).toBeVisible();

  await tabA.getByRole('button', { name: 'Sign out' }).click();
  await tabA.waitForURL(/\/login/);
  await expect(tabB.getByText('Your session has ended.')).toBeVisible();
  await expect(tabB.getByRole('navigation', { name: 'Main' })).toBeHidden();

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

  expireUserSessions(email);

  await page.goto('/dashboard');
  await page.waitForURL(/\/login\?returnUrl=%2Fdashboard/);
});

test('reports an unreachable server without dropping the known identity', async ({ page }) => {
  const email = uniqueEmail('unreachable');
  await registerUser(page, email);
  await loginUser(page, email);

  await page.route('**/auth/users/me', (route) => route.abort());
  await page.evaluate(() => {
    Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true });
    document.dispatchEvent(new Event('visibilitychange'));
  });

  await expect(page.getByRole('alert')).toHaveText(
    'Cannot reach the server. Check your connection and try again.',
  );
  await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
});
