import { expect, test, type Page } from 'playwright/test';

import {
  TEST_PASSWORD,
  contrastRatio,
  loginUser,
  recordApiRequests,
  registerUser,
  uniqueEmail,
} from './helpers';

/** WCAG 2.2 AA checks on the register, login and dashboard screens, all run in a real browser. */

/** Descriptions of the elements keyboard focus visits, in order. */
async function focusTrail(page: Page, steps: number): Promise<string[]> {
  const trail: string[] = [];
  for (let step = 0; step < steps; step += 1) {
    await page.keyboard.press('Tab');
    trail.push(
      await page.evaluate(() => {
        const element = document.activeElement as HTMLElement | null;
        if (element === null || element === document.body) {
          return 'body';
        }
        return (
          element.id ||
          element.getAttribute('aria-label') ||
          element.textContent?.trim() ||
          element.tagName
        );
      }),
    );
  }
  return trail;
}

/** Tabs forward until the wanted control has focus. */
async function tabTo(page: Page, id: string): Promise<void> {
  for (let step = 0; step < 10; step += 1) {
    const focused = await page.evaluate(() => document.activeElement?.id);
    if (focused === id) {
      return;
    }
    await page.keyboard.press('Tab');
  }
  throw new Error(`tabbing never reached #${id}`);
}

test.describe('keyboard operation', () => {
  test('registers, signs in and signs out with the keyboard only', async ({ page }) => {
    const email = uniqueEmail('keyboard');

    await page.goto('/register');
    await expect(page.getByLabel('Email address')).toBeVisible();

    expect(await focusTrail(page, 7)).toEqual([
      'File Ingestion System home',
      'Create account',
      'email',
      'password',
      'Show password',
      'Create account',
      'Sign in',
    ]);

    await page.getByLabel('Email address').focus();
    await page.keyboard.type(email);
    await page.keyboard.press('Tab');
    expect(await page.evaluate(() => document.activeElement?.id)).toBe('password');
    await page.keyboard.type(TEST_PASSWORD);
    await page.keyboard.press('Enter');
    await page.waitForURL(/\/login\?registered=/);

    await page.getByLabel('Email address').focus();
    await page.keyboard.type(email);
    await page.keyboard.press('Tab');
    await page.keyboard.type(TEST_PASSWORD);
    await page.keyboard.press('Enter');
    await page.waitForURL(/\/dashboard/);

    // Signing out is the state-changing request the backend now guards, and it is reached by keyboard here.
    const signOutRequests = recordApiRequests(page);
    await page.getByRole('button', { name: 'Sign out' }).focus();
    await page.keyboard.press('Enter');
    await page.waitForURL(/\/login/);

    const revoked = signOutRequests.filter((request) =>
      request.url.endsWith('/auth/sessions/current'),
    );
    expect(revoked).not.toHaveLength(0);
    for (const request of revoked) {
      expect(request.csrfHeader).not.toBeNull();
    }
  });

  test('submits the sign-in form from a text field with Enter', async ({ page }) => {
    const email = uniqueEmail('keyboard-enter');
    await registerUser(page, email);

    await page.goto('/login');
    await page.getByLabel('Email address').focus();
    await page.keyboard.type(email);
    await page.keyboard.press('Tab');
    expect(await page.evaluate(() => document.activeElement?.id)).toBe('login-password');
    await page.keyboard.type(TEST_PASSWORD);
    await page.keyboard.press('Enter');
    await page.waitForURL(/\/dashboard/);
  });
});

test('shows a visible, sufficiently contrasting focus indicator', async ({ page }) => {
  await page.goto('/login');
  await tabTo(page, 'login-email');

  // The field transitions its colors, so poll until the computed style settles.
  await expect
    .poll(async () => {
      const indicator = await page.evaluate(() => {
        const element = document.activeElement as HTMLElement;
        const style = getComputedStyle(element);
        return {
          outlineStyle: style.outlineStyle,
          outlineWidth: style.outlineWidth,
          outlineColor: style.outlineColor,
        };
      });
      if (indicator.outlineStyle !== 'solid') {
        return 0;
      }
      const background = await page.evaluate(() => {
        let node: Element | null = document.querySelector('main');
        while (node !== null) {
          const value = getComputedStyle(node).backgroundColor;
          if (value !== 'rgba(0, 0, 0, 0)' && value !== 'transparent') {
            return value;
          }
          node = node.parentElement;
        }
        return 'rgb(255, 255, 255)';
      });
      return contrastRatio(indicator.outlineColor, background);
    })
    .toBeGreaterThanOrEqual(3);

  // The indicator is a real outline, not a color-only change.
  const width = await page.evaluate(() =>
    Number.parseFloat(getComputedStyle(document.activeElement as HTMLElement).outlineWidth),
  );
  expect(width).toBeGreaterThanOrEqual(2);
});

test('associates validation errors with their controls', async ({ page }) => {
  await page.goto('/register');
  await page.getByLabel('Email address').fill('not-an-email');
  await page.getByLabel('Password', { exact: true }).fill('short');
  await page.getByRole('button', { name: 'Create account' }).click();

  await expect(page.locator('#email-error')).toHaveText(
    'Enter a valid email address, such as name@example.com.',
  );
  await expect(page.locator('#email')).toHaveAttribute('aria-describedby', /email-error/);
  await expect(page.locator('#email')).toHaveAttribute('aria-invalid', 'true');
  await expect(page.locator('#password-error')).toHaveText('Use at least 15 characters.');
  await expect(page.locator('#password')).toHaveAttribute('aria-describedby', /password-error/);

  // Every control keeps an accessible name throughout.
  await expect(page.getByLabel('Email address')).toBeVisible();
  await expect(page.getByLabel('Password', { exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Create account' })).toBeVisible();
});

test('moves focus to the dashboard heading after navigation', async ({ page }) => {
  const email = uniqueEmail('focus-dashboard');
  await registerUser(page, email);
  await loginUser(page, email);

  expect(await page.evaluate(() => document.activeElement?.id)).toBe('dashboard-heading');

  await page.reload();
  await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
  expect(await page.evaluate(() => document.activeElement?.id)).toBe('dashboard-heading');
});

test('announces a rejected submission through the notification region below the header', async ({
  page,
}) => {
  const email = uniqueEmail('focus-alert');
  await registerUser(page, email);

  await page.goto('/login');
  await page.getByLabel('Email address').fill(email);
  await page.getByLabel('Password', { exact: true }).fill('a-wrong-password-entirely');
  await page.getByRole('button', { name: 'Sign in' }).click();

  const alert = page.getByRole('alert');
  await expect(alert).toHaveText('Incorrect email or password.');
  // The toast owns its disappearance, so the announcement leaves on its own after three seconds.
  await expect(alert).toBeHidden({ timeout: 5000 });
});

/** Computed colors of the pairs the current screen must keep accessible. */
async function contrastPairs(
  page: Page,
  selectors: Record<string, string>,
): Promise<Record<string, { foreground: string; background: string }>> {
  return page.evaluate((entries) => {
    /** Walks up until a painted background is found, because most elements are transparent. */
    const paintedBackground = (element: Element): string => {
      let node: Element | null = element;
      while (node !== null) {
        const background = getComputedStyle(node).backgroundColor;
        if (background !== 'rgba(0, 0, 0, 0)' && background !== 'transparent') {
          return background;
        }
        node = node.parentElement;
      }
      return 'rgb(255, 255, 255)';
    };
    const read = (selector: string) => {
      const element = document.querySelector(selector);
      if (element === null) {
        throw new Error(`missing element: ${selector}`);
      }
      return {
        foreground: getComputedStyle(element).color,
        background: paintedBackground(element),
      };
    };
    return Object.fromEntries(
      Object.entries(entries).map(([label, selector]) => [label, read(selector)]),
    );
  }, selectors);
}

function defineContrastSuite(scheme: 'light' | 'dark'): void {
  test.describe(`${scheme} color scheme contrast`, () => {
    test.use({ colorScheme: scheme });

    test('register screen meets AA contrast', async ({ page }) => {
      await page.goto('/register');
      await expect(page.getByLabel('Email address')).toBeVisible();

      const pairs = await contrastPairs(page, {
        heading: 'main h1',
        muted: 'main .text-muted',
        hint: 'main #email-hint',
        input: 'main input[type="email"]',
        submit: 'main button[type="submit"]',
        link: 'main a[href="/login"]',
      });
      for (const [label, pair] of Object.entries(pairs)) {
        expect(
          contrastRatio(pair.foreground, pair.background),
          `${scheme}: ${label}`,
        ).toBeGreaterThanOrEqual(4.5);
      }

      // 3:1 for the field boundary, a non-text graphic that identifies the control.
      const border = await page.evaluate(() => {
        const input = document.querySelector('main input[type="email"]');
        const style = getComputedStyle(input as Element);
        return { border: style.borderTopColor, background: style.backgroundColor };
      });
      expect(
        contrastRatio(border.border, border.background),
        `${scheme}: field border`,
      ).toBeGreaterThanOrEqual(3);
    });

    test('login screen meets AA contrast, including the failure alert', async ({ page }) => {
      const email = uniqueEmail(`contrast-${scheme}`);
      await registerUser(page, email);
      await page.goto('/login');
      await page.getByLabel('Email address').fill(email);
      await page.getByLabel('Password', { exact: true }).fill('a-wrong-password-entirely');
      await page.getByRole('button', { name: 'Sign in' }).click();
      await expect(page.getByRole('alert')).toBeVisible();

      const pairs = await contrastPairs(page, {
        heading: 'main h1',
        muted: 'main .text-muted',
        input: 'main input[type="email"]',
        submit: 'main button[type="submit"]',
        link: 'main a[href="/register"]',
        alert: 'app-notifications [role="alert"]',
      });

      for (const [label, pair] of Object.entries(pairs)) {
        expect(
          contrastRatio(pair.foreground, pair.background),
          `${scheme}: ${label}`,
        ).toBeGreaterThanOrEqual(4.5);
      }
    });

    test('dashboard screen meets AA contrast', async ({ page }) => {
      const email = uniqueEmail(`dashboard-contrast-${scheme}`);
      await registerUser(page, email);
      await loginUser(page, email);

      const pairs = await contrastPairs(page, {
        heading: 'main #dashboard-heading',
        muted: 'main .text-muted',
        sidebarLink: 'app-sidebar nav a',
        signOut: 'app-sidebar button[type="button"]',
      });

      for (const [label, pair] of Object.entries(pairs)) {
        expect(
          contrastRatio(pair.foreground, pair.background),
          `${scheme}: ${label}`,
        ).toBeGreaterThanOrEqual(4.5);
      }
    });
  });
}

defineContrastSuite('light');
defineContrastSuite('dark');

test.describe('responsive layout', () => {
  for (const viewport of [
    { name: 'mobile', width: 375, height: 667 },
    { name: 'desktop', width: 1440, height: 900 },
  ]) {
    test(`${viewport.name} viewport keeps the screens usable without horizontal overflow`, async ({
      page,
    }) => {
      await page.setViewportSize({ width: viewport.width, height: viewport.height });
      const email = uniqueEmail(`responsive-${viewport.name}`);
      await registerUser(page, email);

      await page.goto('/register');
      await expect(page.getByLabel('Email address')).toBeVisible();
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth),
      ).toBe(true);

      await page.goto('/login');
      await expect(page.getByRole('button', { name: 'Sign in' })).toBeVisible();
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth),
      ).toBe(true);

      // A rejected sign-in surfaces the global notification, so its geometry is verified per viewport.
      await page.getByLabel('Email address').fill(email);
      await page.getByLabel('Password', { exact: true }).fill('a-wrong-password-entirely');
      await page.getByRole('button', { name: 'Sign in' }).click();
      const toast = page.getByRole('alert');
      await expect(toast).toHaveText('Incorrect email or password.');

      const header = await page.getByRole('banner').boundingBox();
      const box = await toast.boundingBox();
      expect(header).not.toBeNull();
      expect(box).not.toBeNull();
      if (header === null || box === null) {
        return;
      }
      // Below the header, flush to the viewport's right edge, and inside the capped width.
      expect(box.y).toBeGreaterThanOrEqual(header.y + header.height);
      expect(box.x + box.width).toBeLessThanOrEqual(viewport.width);
      expect(viewport.width - (box.x + box.width)).toBeLessThanOrEqual(48);
      const cappedShare = viewport.width >= 1024 ? 0.25 : 0.75;
      expect(box.width).toBeLessThanOrEqual(viewport.width * cappedShare + 1);
      // The message wraps inside the card instead of overflowing or clipping.
      const wraps = await toast
        .locator('span')
        .evaluate((node) => node.scrollWidth <= node.clientWidth + 1);
      expect(wraps).toBe(true);

      await page.screenshot({
        path: `../artifacts/screenshots/issue-43/implementation/${viewport.name}/notification.png`,
      });

      // The same region carries the success notice after a registration, captured while it is on screen.
      await page.goto(`/login?registered=${encodeURIComponent(email)}`);
      const success = page.getByRole('status');
      await expect(success).toHaveText(`Account created for ${email}. Sign in to continue.`);
      await page.screenshot({
        path: `../artifacts/screenshots/issue-43/implementation/${viewport.name}/registered-notification.png`,
      });

      await loginUser(page, email);
      await expect(page.getByRole('heading', { name: 'Dashboard' })).toBeVisible();
      await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
      expect(
        await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth),
      ).toBe(true);
    });
  }
});

test.describe('assistive-technology structure', () => {
  test('register screen exposes its form structure', async ({ page }) => {
    await page.goto('/register');
    await expect(page.locator('main')).toMatchAriaSnapshot(`
      - main:
        - region "Create your account":
          - heading "Create your account" [level=1]
          - paragraph: Register once, then sign in with the same email address.
          - text: Email address
          - textbox "Email address"
          - paragraph: The address you sign in with.
          - text: Password
          - textbox "Password"
          - button "Show password"
          - paragraph: Use at least 15 and at most 128 characters.
          - button "Create account"
          - paragraph:
            - text: Already have an account?
            - link "Sign in":
              - /url: /login
    `);
  });

  test('login screen exposes its form structure', async ({ page }) => {
    await page.goto('/login');
    await expect(page.locator('main')).toMatchAriaSnapshot(`
      - main:
        - region "Sign in":
          - heading "Sign in" [level=1]
          - paragraph: Use the email address and password you registered.
          - text: Email address
          - textbox "Email address"
          - paragraph: The address you registered with.
          - text: Password
          - textbox "Password"
          - button "Show password"
          - paragraph: At least 15 characters; the maximum is 128.
          - button "Sign in"
          - paragraph:
            - text: Need an account?
            - link "Create one":
              - /url: /register
    `);
  });

  test('dashboard exposes its statistics and library entry point', async ({ page }) => {
    const email = uniqueEmail('aria-dashboard');
    await registerUser(page, email);
    await loginUser(page, email);

    await expect(page.locator('main')).toMatchAriaSnapshot(`
      - main:
        - region "Dashboard":
          - heading "Dashboard" [level=1]
          - paragraph: Overview of your documents and processing.
          - term: Total documents
          - definition: "0"
          - term: Uploaded
          - definition: "0"
          - term: Pending processing
          - definition: "0"
          - term: Processing
          - definition: "0"
          - term: Completed
          - definition: "0"
          - term: Failed
          - definition: "0"
          - region "Upload a document":
            - heading "Upload a document" [level=2]
            - paragraph: Add one PDF to your private workspace.
            - form "Upload a document":
              - text: PDF file
              - paragraph: "/PDF only\\\\. Maximum file size: \\\\d+ MB\\\\./"
              - button "PDF file"
              - button "Upload PDF"
          - paragraph: Manage all your documents in the library.
          - link "Open document library":
            - /url: /library
    `);

    await expect(page.locator('app-sidebar')).toMatchAriaSnapshot(`
      - complementary:
        - navigation "Main":
          - list:
            - listitem:
              - link "Dashboard":
                - /url: /dashboard
            - listitem:
              - link "Library":
                - /url: /library
        - button "Sign out"
    `);
  });
});
