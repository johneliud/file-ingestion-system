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
  // Covers /documents/events as well: the entry matches the prefix, and the configure hook flushes
  // the response head as soon as the proxy receives it, because the proxy pipes the body as a
  // stream and an event stream writes no body byte until its first heartbeat, which would
  // otherwise hold the head, and with it the whole subscription, until that heartbeat lands.
  '/documents': {
    target,
    secure: false,
    changeOrigin: true,
    configure(proxy) {
      proxy.on('proxyRes', (_proxyRes, _req, res) => {
        // The outgoing passes copy the status and the headers onto the response, so the flush
        // waits for the microtask that follows them.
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
