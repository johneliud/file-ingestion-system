import { mkdirSync, writeFileSync } from 'node:fs';
import { loadEnvFile } from 'node:process';

const environmentsFolder = new URL('../src/environments/', import.meta.url);
const prodFile = new URL('../src/environments/environment.ts', import.meta.url);
const devFile = new URL('../src/environments/environment.development.ts', import.meta.url);
const envFile = new URL('../.env', import.meta.url);

main();

/** Single-quoted TypeScript literal, because prettier formats the generated file with single quotes. */
function literal(value) {
  return `'${value.replaceAll('\\', '\\\\').replaceAll("'", "\\'")}'`;
}

function loadDotEnvIfPresent(fileUrl) {
  try {
    loadEnvFile(fileUrl);
  } catch (err) {
    if (err?.code !== 'ENOENT') {
      throw err;
    }
  }
}

function renderEnvFile(production, apiBaseUrl) {
  return [
    "import type { AppEnvironment } from './app-environment';",
    '',
    '/** Generated configuration from environment variables or .env; empty apiBaseUrl keeps requests same-origin. */',
    'export const environment: AppEnvironment = {',
    `  production: ${production},`,
    `  apiBaseUrl: ${literal(apiBaseUrl)},`,
    '};',
    '',
  ].join('\n');
}

function main() {
  loadDotEnvIfPresent(envFile);

  const apiBaseUrl = process.env.API_BASE_URL?.trim() ?? '';

  mkdirSync(environmentsFolder, { recursive: true });
  writeFileSync(prodFile, renderEnvFile(true, apiBaseUrl));
  writeFileSync(devFile, renderEnvFile(false, apiBaseUrl));

  console.log(`Generated environments with apiBaseUrl=${JSON.stringify(apiBaseUrl)}`);
}
