// Dev-server proxy: the target comes from environment or .env, so the backend address lives in one place.
import { loadEnvFile } from 'node:process';

const envFile = new URL('./.env', import.meta.url);

try {
  loadEnvFile(envFile);
} catch (err) {
  if (err?.code !== 'ENOENT') {
    throw err;
  }
}

const target = process.env.API_PROXY_TARGET?.trim() || 'http://localhost:8080';

export default {
  '/auth': {
    target,
    secure: false,
    changeOrigin: true,
  },
  '/documents': {
    target,
    secure: false,
    changeOrigin: true,
  },
  '/health': {
    target,
    secure: false,
    changeOrigin: true,
  },
};
