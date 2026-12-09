import { defineConfig, devices } from 'playwright/test';

/**
 * End-to-end stack: a real backend (`go run ./cmd/api`) pointed at the test database plus the
 * Angular dev server, so browser requests travel through the proxy exactly as a developer's do.
 * No authentication behaviour is mocked anywhere in these specs.
 */

/** Test fixture, not a secret: the backend requires exactly 32 bytes and only local test sessions are signed with it. */
const fallbackAuthSecret = 'e2e-playwright-auth-secret-00001';

const testDatabaseUrl = process.env.TEST_DATABASE_URL ?? process.env.DATABASE_URL ?? '';
const apiPort = process.env.E2E_API_PORT ?? '8080';
const webPort = process.env.E2E_WEB_PORT ?? '4300';
const authSecret = process.env.AUTH_SECRET ?? fallbackAuthSecret;

if (testDatabaseUrl === '') {
  throw new Error(
    'e2e needs the test database: set TEST_DATABASE_URL (or DATABASE_URL), e.g. ' +
      'TEST_DATABASE_URL=postgres://USER:PASSWORD@localhost:5432/files_ingestion_test?sslmode=disable',
  );
}

export default defineConfig({
  testDir: './e2e',
  // One backend and one shared test database: serial runs keep every spec deterministic and re-runnable.
  fullyParallel: false,
  workers: 1,
  reporter: [['line']],
  timeout: 30_000,
  expect: { timeout: 10_000 },
  use: {
    baseURL: `http://127.0.0.1:${webPort}`,
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  webServer: [
    {
      name: 'backend',
      command: 'go run ./cmd/api',
      cwd: '../backend',
      url: `http://127.0.0.1:${apiPort}/health/live`,
      // Never reuse: only a backend this run started is guaranteed to read TEST_DATABASE_URL.
      reuseExistingServer: false,
      timeout: 180_000,
      env: {
        APP_ENV: 'test',
        DATABASE_URL: testDatabaseUrl,
        AUTH_SECRET: authSecret,
        API_HOST: '127.0.0.1',
        API_PORT: apiPort,
        LOG_FORMAT: 'text',
      },
    },
    {
      name: 'frontend',
      // `npm start` regenerates the environment files and serves through proxy.conf.js.
      command: `npm start -- --port ${webPort}`,
      cwd: '.',
      url: `http://127.0.0.1:${webPort}`,
      reuseExistingServer: !process.env.CI,
      timeout: 180_000,
      env: {
        // Same-origin requests through the dev proxy, which is the configuration production ships.
        API_BASE_URL: '',
        API_PROXY_TARGET: `http://127.0.0.1:${apiPort}`,
      },
    },
  ],
});
