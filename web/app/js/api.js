// Talks to the hub, or to the built-in sample when the page runs with no server.

export class ApiError extends Error {
  constructor(message, code, status, body) {
    super(message);
    this.code = code;
    this.status = status;
    this.body = body || {};
  }
}

let org = '';
try { org = localStorage.getItem('team') || ''; } catch { /* storage is blocked */ }
export const setOrg = (id) => { org = id || ''; try { localStorage.setItem('team', org); } catch { /* lasts until reload */ } };

// The local page is unlocked by a key kept in this page's own storage, because other programs
// on the same machine could otherwise be handed the sign-in cookie.
export function keepKey() {
  const m = location.hash.match(/^#key=([\w-]+)/);
  if (!m) return;
  try { localStorage.setItem('gh_key', m[1]); } catch { /* private window: works until reload */ }
  key = m[1];
  history.replaceState(null, '', location.pathname + location.search + '#/');
}
let key = '1';
try { key = localStorage.getItem('gh_key') || '1'; } catch { /* storage is blocked */ }

// A team's board has no such key and refuses one left over from a local page at the same address.
function dropKey(me) {
  if (me?.mode !== 'team') return;
  key = '1';
  try { localStorage.removeItem('gh_key'); } catch { /* storage is blocked */ }
}

const headers = (more) => ({ 'X-Gatehouse': key, ...(org && { 'X-Org': org }), ...more });

async function failure(res) {
  let data = {};
  try { data = await res.json(); } catch { /* not JSON */ }
  return new ApiError(data.error || `Gatehouse had a problem (${res.status}). Try again in a moment.`, data.code || 'error', res.status, data);
}

const lost = (method) => new ApiError(method === 'GET'
  ? 'Gatehouse cannot be reached right now.'
  : 'No answer came back, so this may not have gone through. Check your connection and try again.', 'offline', 0);

const hub = {
  async request(method, path, body) {
    let res;
    try {
      res = await fetch(path, {
        method, credentials: 'same-origin',
        headers: headers(body === undefined ? {} : { 'Content-Type': 'application/json' }),
        body: body === undefined ? undefined : JSON.stringify(body),
        signal: AbortSignal.timeout?.(60000),
      });
    } catch {
      throw lost(method);
    }
    if (!res.ok) {
      const e = await failure(res);
      if (path === '/api/me') dropKey(e.body);
      throw e;
    }
    if (res.status === 204) return {};
    if (!(res.headers.get('Content-Type') || '').includes('json')) return res.blob();
    let data;
    try { data = await res.json(); } catch { throw lost(method); } // it broke off half-way
    if (path === '/api/me') dropKey(data);
    return data;
  },

  // Reads server-sent events with fetch, because EventSource cannot send the key.
  stream(after, focus, on) {
    const stop = new AbortController();
    (async () => {
      try {
        const res = await fetch(`/api/stream?${new URLSearchParams({ after, focus })}`, { headers: headers({ Accept: 'text/event-stream' }), signal: stop.signal, cache: 'no-store' });
        if (!res.ok) throw await failure(res);
        on.open();
        const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
        let buf = '';
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          buf += value.replace(/\r/g, '');
          for (let end; (end = buf.indexOf('\n\n')) >= 0; buf = buf.slice(end + 2)) {
            const m = { event: 'message', id: '', data: '' };
            for (const line of buf.slice(0, end).split('\n')) {
              const c = line.indexOf(':');
              if (c > 0) { const k = line.slice(0, c); const v = line.slice(c + 1).replace(/^ /, ''); m[k] = k === 'data' && m.data ? `${m.data}\n${v}` : v; }
            }
            on.message(m.event, m.data ? JSON.parse(m.data) : null, Number(m.id) || 0);
          }
        }
        on.lost();
      } catch (e) {
        if (!stop.signal.aborted) on.lost(e);
      }
    })();
    return () => stop.abort();
  },
};

let transport = hub;
export const setTransport = (t) => { transport = t; };
export const openStream = (after, focus, on) => transport.stream(after, focus, on);
export const get = (path) => transport.request('GET', path);
export const post = (path, body = {}) => transport.request('POST', path, body);
export const patch = (path, body) => transport.request('PATCH', path, body);
export const del = (path) => transport.request('DELETE', path);

// ---- Passkeys: the browser wants raw bytes, the hub sends base64url text. ----

const bytes = (s) => Uint8Array.from(atob(s.replace(/-/g, '+').replace(/_/g, '/')), (c) => c.charCodeAt(0));
const text = (b) => btoa(String.fromCharCode(...new Uint8Array(b))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
const list = (l) => (l || []).map((c) => ({ ...c, id: bytes(c.id) }));

export const passkeysWork = () => typeof PublicKeyCredential === 'function' && !!navigator.credentials;

async function ask(fn) {
  try {
    const c = await fn();
    if (c) return c;
  } catch (e) {
    if (e.name === 'InvalidStateError') throw new ApiError('This device already has a passkey here.', 'exists', 0);
  }
  throw new ApiError('The passkey was not used. Try again when you are ready.', 'cancelled', 0);
}

export async function makePasskey(publicKey) {
  const o = { ...publicKey, challenge: bytes(publicKey.challenge), user: { ...publicKey.user, id: bytes(publicKey.user.id) }, excludeCredentials: list(publicKey.excludeCredentials) };
  const c = await ask(() => navigator.credentials.create({ publicKey: o }));
  return {
    id: c.id, rawId: text(c.rawId), type: c.type, clientExtensionResults: c.getClientExtensionResults(),
    response: {
      attestationObject: text(c.response.attestationObject), clientDataJSON: text(c.response.clientDataJSON),
      transports: c.response.getTransports?.() || [],
    },
  };
}

export async function usePasskey(publicKey) {
  const o = { ...publicKey, challenge: bytes(publicKey.challenge), allowCredentials: list(publicKey.allowCredentials) };
  const c = await ask(() => navigator.credentials.get({ publicKey: o }));
  const r = c.response;
  return {
    id: c.id, rawId: text(c.rawId), type: c.type, clientExtensionResults: c.getClientExtensionResults(),
    response: {
      authenticatorData: text(r.authenticatorData), clientDataJSON: text(r.clientDataJSON),
      signature: text(r.signature), userHandle: r.userHandle ? text(r.userHandle) : null,
    },
  };
}
