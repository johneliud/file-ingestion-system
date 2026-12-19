import { defineConfig, devices } from 'playwright/test';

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
      reuseExistingServer: false,
      timeout: 180_000,
      env: {
        APP_ENV: 'test',
        DATABASE_URL: testDatabaseUrl,
        AUTH_SECRET: authSecret,
        AUTH_BASE_URL: `http://127.0.0.1:${webPort}`,
        API_HOST: '127.0.0.1',
        API_PORT: apiPort,
        LOG_FORMAT: 'text',
      },
    },
    {
      name: 'frontend',
      command: `npm start -- --port ${webPort}`,
      cwd: '.',
      url: `http://127.0.0.1:${webPort}`,
      reuseExistingServer: !process.env.CI,
      timeout: 180_000,
      env: {
        API_BASE_URL: '',
        API_PROXY_TARGET: `http://127.0.0.1:${apiPort}`,
      },
    },
  ],
});
