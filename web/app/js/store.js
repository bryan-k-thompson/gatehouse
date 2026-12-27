// Everything the page knows, and how it stays current.
import * as api from './api.js';
import { redraw } from './dom.js';

export const S = {
  me: null, signedOut: null, bootError: '',
  tasks: new Map(), projects: [], runners: [], seq: 0, loaded: false,
  conn: 'connecting', lostAt: 0, tick: 0,
  open: null, // the task being looked at: {id, pages, ids, more, last, error, diff, diffHead, diffError}, and what story.js draws of it
  toast: null, sample: false,
};

export const ROLES = ['viewer', 'member', 'admin', 'owner'];
export const can = (role) => ROLES.indexOf(S.me?.role) >= ROLES.indexOf(role);
export const isMe = (id) => !!id && id === S.me?.user?.id;
export const project = (id) => S.projects.find((p) => p.id === id);
export const runner = (id) => S.runners.find((r) => r.id === id);
export const away = (t) => t.offline || runner(t.runner)?.online !== true;
export const ownRule = (t) => !!S.me?.org?.other_approver && isMe(t.created_by);
// Someone has pressed Approve and the machine has not answered yet: the hub then offers approval to nobody.
export const pressed = (t) => t.state === 'ready' && can('member') && !t.can_approve && !t.can_override && !ownRule(t) && !!t.head;

let toastTimer;
export function toast(text, bad) {
  clearTimeout(toastTimer);
  S.toast = { text, bad: !!bad };
  toastTimer = setTimeout(() => { S.toast = null; redraw(); }, bad ? 9000 : 5000);
  redraw();
}

// attempt runs a request, shows what went wrong in a toast, and returns null on failure.
export async function attempt(work) {
  try {
    const r = (await work()) ?? {};
    if (r.online === false) toast('Saved. That machine is out of touch, so it will happen when it is back.');
    return r;
  } catch (e) {
    toast(e.message, true);
    return null;
  }
}

// ---- Which part of the board a task belongs to ----

// A task that should be moving but is silent asks for a look, until the person says they will wait.
const waved = new Map();
export const silent = (t) => !!t.quiet_since && waved.get(t.id) !== t.quiet_since;
export const waitFor = (t) => { waved.set(t.id, t.quiet_since); redraw(); };

export function groupOf(t) {
  if (silent(t) && can('member')) return 'you';
  if (t.state === 'waiting' || t.state === 'failed') return can('member') ? 'you' : 'others';
  if (pressed(t)) return 'running';
  if (t.state === 'ready') return can('member') && !ownRule(t) ? 'you' : 'others';
  if (t.state === 'merged' || t.state === 'found' || t.state === 'stopped') return 'done';
  return 'running';
}

const FIRST = { waiting: 0, ready: 1, failed: 2 };
const place = (t) => FIRST[t.state] ?? 3;
export function groups(filter) {
  const g = { you: [], others: [], running: [], done: [] };
  for (const t of S.tasks.values()) if (!filter || filter(t)) g[groupOf(t)].push(t);
  const newest = (a, b) => (a.updated_at < b.updated_at ? 1 : -1);
  const turn = (a, b) => place(a) - place(b) || (a.updated_at > b.updated_at ? 1 : -1);
  g.you.sort(turn);
  g.others.sort(turn);
  // Running tasks keep their place, so rows do not jump about while agents talk.
  g.running.sort((a, b) => (a.created_at < b.created_at ? 1 : -1));
  g.done.sort(newest);
  return g;
}

// ---- Loading ----

export async function boot() {
  S.bootError = '';
  try {
    S.me = await api.get('/api/me');
    S.signedOut = null;
    if (!S.me.org) return redraw();
    api.setOrg(S.me.org.id);
    await refresh();
    connect();
  } catch (e) {
    if (e.code === 'not_member') { api.setOrg(''); S.me = null; return boot(); } // removed from that team: fall back to another one, or none
    if (e.status === 401) S.signedOut = { mode: e.body.mode || 'team', signup: e.body.signup || 'open', code: e.code, text: e.message };
    else {
      S.bootError = e.message;
      setTimeout(() => { if (S.bootError) boot(); }, 4000);
    }
  }
  redraw();
}

export async function refresh() {
  const s = await api.get('/api/state');
  S.tasks = new Map((s.tasks || []).map((t) => [t.id, t]));
  S.projects = s.projects || [];
  S.runners = s.runners || [];
  S.seq = Math.max(S.seq, s.seq || 0);
  S.loaded = true;
  redraw();
}

let soon;
const refreshSoon = () => { clearTimeout(soon); soon = setTimeout(() => refresh().catch(() => {}), 300); };

export async function switchOrg(id) {
  api.setOrg(id);
  close?.();
  Object.assign(S, { tasks: new Map(), projects: [], runners: [], seq: 0, loaded: false, open: null });
  dropCache();
  redraw();
  const me = await attempt(() => api.get('/api/me'));
  if (me) { S.me = me; await attempt(refresh); connect(); }
}

// ---- The live line ----

let close = null;
let retry;
let alive = 0;

export function connect() {
  close?.();
  clearTimeout(retry);
  alive = Date.now();
  close = api.openStream(S.seq, (!S.open?.behind && S.open?.id) || '', {
    open() {
      alive = Date.now();
      const was = S.conn;
      S.conn = 'ok';
      if (was === 'lost') { refresh().catch(() => {}); if (S.open) catchUp(); }
      redraw();
    },
    message(type, data, seq) {
      alive = Date.now();
      if (type === 'reload') return startOver();
      if (type !== 'change' || !data) return;
      const { event, task } = data;
      if (seq) S.seq = seq;
      if (task) S.tasks.set(task.id, { ...S.tasks.get(task.id), ...task });
      if (!event?.task) refreshSoon();
      else if (event.id && S.open?.id === event.task) addEvent(event, seq);
      redraw();
    },
    lost,
  });
}

function lost(e) {
  if (e?.status === 401 || e?.status === 403) { close = null; S.me = null; boot(); return; }
  if (S.conn !== 'lost') { S.conn = 'lost'; S.lostAt = Date.now(); redraw(); }
  clearTimeout(retry);
  retry = setTimeout(connect, 2500);
}

// startOver is for when the hub says this page is too far behind to be sent every single thing it missed.
function startOver() {
  close?.();
  close = null;
  clearTimeout(retry);
  retry = setTimeout(async () => {
    S.seq = 0;
    try { await refresh(); } catch (e) { return lost(e); }
    connect();
    if (S.open) (S.open.last > S.seq ? readAnew : catchUp)(); // further than the hub itself: it was put back from a backup
  }, 300);
}

// The hub sends something every 20 seconds. Phones cut connections in the background without saying so.
function lookAlive() {
  if (S.me && close && Date.now() - alive > 50000) {
    if (S.conn !== 'lost') { S.conn = 'lost'; S.lostAt = alive; }
    connect();
  }
}

export function startClocks() {
  setInterval(() => { S.tick++; lookAlive(); redraw(); }, 20000);
  document.addEventListener('visibilitychange', () => { if (!document.hidden) { S.tick++; lookAlive(); redraw(); } });
  window.addEventListener('online', () => { if (S.conn === 'lost') connect(); });
}

// ---- One task ----

// A long job is read a page at a time, newest first. Pages stand in S.open.pages, oldest first: {first, events, size}.
const PAGE = { events: 1000, size: 1.5e6 };
const HELD = 8e6; // about this much text is kept

const weight = (e) => 200 + (e.data?.text?.length || 0);
const printed = (e) => (e && e.kind.startsWith('agent.') ? e.id : '');
const pageOf = (r) => ({ first: r.first, events: r.events, size: r.events.reduce((n, e) => n + weight(e), 0) });

// trim keeps what is held within bounds. Old pages go first. When the reader is in the oldest one, nothing newer is
// taken in, nor asked of the hub: the page is then behind, until the reader asks for more.
function trim(o) {
  while (o.pages.length > 2 && o.pages.reduce((n, p) => n + p.size, 0) > HELD) {
    if (o.pages[0].events.some((e) => e.id === o.from)) { o.behind = true; connect(); return; }
    for (const e of o.pages.shift().events) o.ids.delete(e.id);
    o.more = true;
  }
}

// addEvent puts an event at the end. While older ones are still on their way, it waits its turn.
function addEvent(e, place) {
  const o = S.open;
  if (o.behind) return;
  if (o.queue) { o.queue.push([e, place]); return; }
  if (place > o.last) { o.last = place; o.tail = printed(e); }
  if (o.ids.has(e.id)) return;
  o.ids.add(e.id);
  let p = o.pages.at(-1);
  if (!p || (place && (p.events.length >= PAGE.events || p.size >= PAGE.size))) o.pages.push(p = { first: place, events: [], size: 0 });
  p.events = [...p.events, e];
  p.size += weight(e);
  trim(o);
}

export function openTask(id, at = '') {
  if (S.open?.id !== id) {
    S.open = id ? { id, at, sought: '', pages: [], ids: new Set(), last: 0, tail: '', loading: true, queue: null } : null;
    if (S.me) connect(); // the line sends every event of the open task, and only highlights of the rest
    if (id) catchUp();
  } else if (at && at !== S.open.at) {
    S.open.at = at;
    if (!S.open.loading && !S.open.error) find(S.open);
  }
}

// catchUp reads the newest page, or everything after what is already here. It asks from the last thing here on, if the
// agent printed that: when the hub has let go of it meanwhile, so it has of some that followed, and the story says so.
export async function catchUp() {
  const o = S.open;
  o.again = true;
  if (o.reading || o.behind) return;
  o.reading = true;
  o.queue ??= [];
  try {
    for (let later = false; (later || o.again) && !o.behind;) {
      if (!later) o.again = false;
      const { tail } = o;
      const r = await api.get(`/api/tasks/${encodeURIComponent(o.id)}${o.last ? `?after=${o.last - (tail ? 1 : 0)}` : ''}`);
      if (S.open !== o) return;
      S.tasks.set(o.id, r.task);
      o.prompt = r.task.prompt;
      o.error = '';
      later = !!o.last && r.more;
      const events = r.events.filter((e) => !o.ids.has(e.id));
      if (!o.last) o.more = r.more;
      const [next] = r.events;
      if (tail && events.length && (next.id !== tail || next.kind === 'agent.cut')) events.unshift({ id: `gap-${o.last}`, kind: 'agent.cut', at: next.at, data: next.kind === 'agent.cut' ? next.data : {} });
      if (events.length) o.pages.push(pageOf({ ...r, events }));
      for (const e of events) o.ids.add(e.id);
      if (r.last > o.last) { o.last = r.last; o.tail = printed(r.events.at(-1)); }
      if (!events.length) later = false;
      trim(o);
    }
  } catch (e) {
    if (S.open !== o) return;
    o.error = e.message;
    if (!(e.status >= 400 && e.status < 500)) setTimeout(() => { if (S.open === o && o.error) catchUp(); }, 4000);
  }
  o.reading = false;
  o.loading = false;
  if (!o.error) {
    const waiting = o.queue;
    o.queue = null;
    for (const [e, place] of waiting) addEvent(e, place);
    if (o.at !== o.sought) find(o);
  }
  redraw();
}

// readOn takes in more of what came later, once the reader is at the end of what is held.
export async function readOn() {
  S.open.behind = false;
  connect();
  await catchUp();
}

// readAnew lets go of everything and starts from the newest page.
export async function readAnew() {
  Object.assign(S.open, { pages: [], ids: new Set(), last: 0, tail: '', more: false, behind: false, loading: true });
  connect();
  redraw();
  await catchUp();
}

export async function readOlder() {
  const o = S.open;
  const [oldest] = o.pages;
  const r = await api.get(`/api/tasks/${encodeURIComponent(o.id)}?before=${oldest.first}`);
  if (S.open !== o || o.pages[0] !== oldest) return;
  o.more = r.more && r.events.length > 0;
  if (r.events.length) o.pages.unshift(pageOf(r));
  for (const e of r.events) o.ids.add(e.id);
}

// find looks for the moment a link points at, by an event's id or by a time, going back a page at a time.
async function find(o) {
  const { at } = o;
  const time = /^\d{4}-\d\d-\d\dT/.test(at) ? Date.parse(at) : NaN;
  const far = (e) => Math.abs(Date.parse(e.at) - time);
  const seek = () => {
    if (Number.isNaN(time)) return o.ids.has(at) && at;
    if (!o.pages.length || (o.more && Date.parse(o.pages[0].events[0].at) > time)) return null;
    // A time comes from the record, which is about people and the gate, never about what the agent printed.
    const all = o.pages.flatMap((p) => p.events);
    const some = all.filter((e) => !e.kind.startsWith('agent.'));
    return (some.length ? some : all).reduce((best, e) => (far(e) <= far(best) ? e : best)).id;
  };
  Object.assign(o, { sought: at, finding: true, here: '', missing: false });
  redraw();
  try {
    let hit;
    while (!(hit = seek()) && o.more) {
      await readOlder();
      if (S.open !== o || o.at !== at) return;
    }
    Object.assign(o, hit ? { here: hit } : { missing: true, from: '', to: '', mark: '' });
  } catch (e) { toast(e.message, true); }
  o.finding = false;
  redraw();
}

export async function loadDiff(t) {
  const o = S.open;
  if (!o || o.id !== t.id || o.diffHead === t.head) return;
  o.diffHead = t.head;
  o.diffError = '';
  try {
    const d = await api.get(`/api/tasks/${encodeURIComponent(t.id)}/diff`);
    if (o.diffHead === t.head) o.diff = d;
  } catch (e) {
    o.diffError = e.message;
  }
  redraw();
}

// ---- Things fetched once per visit to a screen ----

const cache = new Map();
export function dropCache(prefix = '') { for (const k of cache.keys()) if (k.startsWith(prefix)) cache.delete(k); }
export function fetched(path) {
  let c = cache.get(path);
  if (!c) {
    c = { loading: true };
    cache.set(path, c);
    api.get(path).then((d) => { c.data = d; }, (e) => { c.error = e.message; }).finally(() => { c.loading = false; redraw(); });
  }
  return c;
}
