import { mkdirSync, writeFileSync } from 'node:fs';
import { loadEnvFile } from 'node:process';

type ErrnoLike = { code?: unknown };

const environmentsFolder: URL = new URL('../src/environments/', import.meta.url);
const prodFile: URL = new URL('../src/environments/environment.ts', import.meta.url);
const devFile: URL = new URL('../src/environments/environment.development.ts', import.meta.url);
const envFile: URL = new URL('../.env', import.meta.url);

main();

function literal(value: string): string {
  return `'${value.replaceAll('\\', '\\\\').replaceAll("'", "\\'")}'`;
}

function loadDotEnvIfPresent(fileUrl: URL): void {
  try {
    loadEnvFile(fileUrl);
  } catch (err) {
    if ((err as ErrnoLike | null | undefined)?.code !== 'ENOENT') {
      throw err;
    }
  }
}

function renderEnvFile(production: boolean, apiBaseUrl: string): string {
  return [
    "import type { AppEnvironment } from './app-environment';",
    '',
    'export const environment: AppEnvironment = {',
    `  production: ${production},`,
    `  apiBaseUrl: ${literal(apiBaseUrl)},`,
    '};',
    '',
  ].join('\n');
}

function main(): void {
  loadDotEnvIfPresent(envFile);

  const apiBaseUrl: string = process.env.API_BASE_URL?.trim() ?? '';

  mkdirSync(environmentsFolder, { recursive: true });
  writeFileSync(prodFile, renderEnvFile(true, apiBaseUrl));
  writeFileSync(devFile, renderEnvFile(false, apiBaseUrl));

  console.log(`Generated environments with apiBaseUrl=${JSON.stringify(apiBaseUrl)}`);
}
