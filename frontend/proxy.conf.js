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
    configure(proxy) {
      proxy.on('proxyRes', (_proxyRes, _req, res) => {
        queueMicrotask(() => {
          if (res.headersSent || res.writableEnded) {
            return;
          }
          res.writeHead(res.statusCode, res.getHeaders());
          res.flushHeaders();
        });
      });
    },
  },
  '/health': {
    target,
    secure: false,
    changeOrigin: true,
  },
};
