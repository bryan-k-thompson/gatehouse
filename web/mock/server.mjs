// A stand-in hub for working on the page: node web/mock/server.mjs [port] [scene]
// It serves web/app with the real security headers and answers the API from the page's own sample.
import { createServer } from 'node:http';
import { readFile } from 'node:fs/promises';
import { extname, join, normalize } from 'node:path';
import { fileURLToPath } from 'node:url';
import { createSample } from '../app/js/sample.js';

const root = fileURLToPath(new URL('../app/', import.meta.url));
const TYPES = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png', '.woff2': 'font/woff2', '.webmanifest': 'application/manifest+json', '.txt': 'text/plain' };
export const CSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; manifest-src 'self'; worker-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";

export function serve({ port = 0, ...options } = {}) {
  const sample = createSample(options);
  const lines = new Set();
  const server = createServer(async (req, res) => {
    const url = new URL(req.url, 'http://x');
    const send = (code, body) => { res.writeHead(code, { 'Content-Type': 'application/json' }); res.end(JSON.stringify(body)); };
    if (url.pathname === '/api/stream') {
      res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-store' });
      res.write(': hello\n\n');
      const close = sample.stream(0, '', { open() {}, message: (type, data, id) => res.write(`event: ${type}\n${id ? `id: ${id}\n` : ''}data: ${JSON.stringify(data)}\n\n`) });
      lines.add(res);
      res.on('close', () => { close(); lines.delete(res); });
      return;
    }
    if (url.pathname.startsWith('/api/')) {
      let raw = '';
      for await (const c of req) raw += c;
      const key = req.headers['x-gatehouse'];
      if (!key || (req.method !== 'GET' && options.scene !== 'local' && key !== '1')) return send(403, { error: 'This request did not come from the Gatehouse page.', code: 'origin' });
      try {
        const out = await sample.request(req.method, req.url, raw ? JSON.parse(raw) : undefined);
        if (out instanceof Blob) { res.writeHead(200, { 'Content-Type': 'text/csv' }); return res.end(await out.text()); }
        send(200, out);
      } catch (e) { send(e.status || 500, { error: e.message, code: e.code, ...e.body }); }
      return;
    }
    const path = normalize(join(root, url.pathname === '/' ? 'index.html' : decodeURIComponent(url.pathname)));
    if (!path.startsWith(root)) return res.writeHead(404).end();
    try {
      const body = await readFile(path);
      res.writeHead(200, { 'Content-Type': TYPES[extname(path)] || 'application/octet-stream', 'Content-Security-Policy': CSP, 'X-Content-Type-Options': 'nosniff', 'Cache-Control': 'no-cache' });
      res.end(body);
    } catch { res.writeHead(404).end(); }
  });
  // cut drops every live line, and behind says on each that the page has missed too much, to see how the page copes.
  return new Promise((ok) => server.listen(port, '127.0.0.1', () => ok({ url: `http://127.0.0.1:${server.address().port}`, cut: () => lines.forEach((l) => l.destroy()), behind: () => lines.forEach((l) => l.end('event: reload\ndata: {}\n\n')), close: () => { lines.forEach((l) => l.destroy()); server.close(); server.closeAllConnections(); } })));
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const { url } = await serve({ port: Number(process.argv[2]) || 4780, scene: process.argv[3] || 'all' });
  console.log(url);
}
