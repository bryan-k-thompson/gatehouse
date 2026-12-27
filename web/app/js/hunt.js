// A bug hunt: where it looks, what it found with the proof for each, and the button that has one repaired.
import * as api from './api.js';
import { h, redraw } from './dom.js';
import { S, attempt, can } from './store.js';
import { busy, button, set, ui } from './parts.js';
import { prose } from './text.js';
import { agentName, count, stateWord } from './words.js';

const AREA = { waiting: 'Next', looking: 'Looking', done: 'Looked through', cut: 'Cut short' };
const SEVERITY = { high: 'Serious', medium: 'Medium', low: 'Small' };
const RANK = { high: 0, medium: 1, low: 2 };
const byWeight = (a, b) => (RANK[a.severity] ?? 1) - (RANK[b.severity] ?? 1) || Number(a.id.slice(1)) - Number(b.id.slice(1));

export const live = (t) => ['queued', 'working'].includes(t.state);

// The board has a line about each bug; what else there is comes when somebody opens the hunt, and again when it changed.
function details(t) {
  const o = S.open;
  const now = t.hunt.bugs.map((b) => b.id + b.state).join(' ');
  if (o.bugsAt !== now && !o.bugsBusy) {
    o.bugsBusy = true;
    api.get(`/api/tasks/${encodeURIComponent(t.id)}/bugs`).then((r) => { o.bugs = r.bugs; o.bugsAt = now; }, () => new Promise((r) => { setTimeout(r, 4000); }))
      .finally(() => { o.bugsBusy = false; if (S.open === o) redraw(); });
  }
  const full = new Map((o.bugs || []).map((b) => [b.id, b]));
  return t.hunt.bugs.map((b) => ({ ...full.get(b.id), ...b }));
}

const fixes = (t) => {
  const m = new Map();
  for (const x of S.tasks.values()) if (x.from?.hunt === t.id && x.state !== 'stopped') m.set(x.from.bug, x);
  return m;
};

const modeOf = (project) => { try { return localStorage.getItem(`mode-${project}`) === 'auto' ? 'auto' : 'ask'; } catch { return 'ask'; } };

async function fix(t, ids) {
  const r = await attempt(() => api.post(`/api/tasks/${encodeURIComponent(t.id)}/fix`, { bugs: ids, mode: modeOf(t.project) }));
  for (const x of r?.tasks || []) S.tasks.set(x.id, x);
  redraw();
}

function repair(t, b, fixed) {
  const x = fixed.get(b.id);
  if (x) return h('p', { class: 'bug-fix' }, h('a', { href: `#/task/${encodeURIComponent(x.id)}` }, x.state === 'merged' ? 'Fixed and merged' : 'Open the fix'), x.state !== 'merged' && h('span', { class: 'dim' }, stateWord[x.state] || x.state));
  if (!can('member')) return null;
  const key = `fix-${b.id}`;
  return h('div', { class: 'answers' }, button(ui[key] ? 'Starting…' : 'Fix this', busy(key, () => fix(t, [b.id])), { class: b.state === 'aside' ? 'btn small' : 'btn main', disabled: !!ui[key], 'data-test': 'fix' }));
}

const where = (b) => b.file && h('code', { class: 'bug-where' }, b.line ? `${b.file}:${b.line}` : b.file);

function proof(b) {
  if (!b.evidence) return null;
  return h('details', { class: 'steps' }, h('summary', null, 'See the proof'),
    h('p', { class: 'dim' }, 'Gatehouse ran this small test itself, in a sealed-off copy of the project. It fails now, and a fix can only be merged once it passes.'),
    h('pre', { class: 'command', tabindex: '0', 'aria-label': 'What it printed' }, h('code', null, `$ ${b.evidence.command}\n${(b.evidence.tail || '').trim()}`)),
    (b.evidence.files || []).map((f) => [h('p', { class: 'dim' }, f.path), h('pre', { class: 'command', tabindex: '0', 'aria-label': f.path }, h('code', null, f.text))]));
}

function bug(t, b, fixed) {
  return h('article', { class: 'bug', key: b.id, 'data-state': b.state, 'data-severity': b.severity, 'data-bug': b.id },
    h('div', { class: 'bug-top' }, h('span', { class: 'sev' }, SEVERITY[b.severity] || SEVERITY.medium), h('span', { class: `bug-is ${b.state}` }, b.state === 'proven' ? 'Proven' : 'Likely')),
    h('h3', null, b.title), where(b), b.text && h('div', { class: 'bug-text' }, prose(b.text)),
    b.why && h('details', { class: 'steps' }, h('summary', null, `What ${b.checker ? agentName(b.checker) : 'the checker'} found when it checked`), prose(b.why)),
    proof(b), repair(t, b, fixed));
}

function aside(t, list, fixed) {
  if (!list.length) return null;
  return h('details', { class: 'steps aside', open: !!ui.aside, ontoggle: (e) => { if (!!ui.aside !== e.target.open) set('aside', e.target.open); } },
    h('summary', null, `${count(list.length, 'find')} set aside`, h('span', { class: 'dim' }, ' wrong, meant to be so, or too small to matter')),
    ui.aside && list.map((b) => h('div', { class: 'item', key: b.id, 'data-bug': b.id }, h('p', null, h('strong', null, b.title), ' ', where(b)), b.why && h('p', { class: 'dim' }, b.why), repair(t, b, fixed))));
}

export function areas(t) {
  return h('ul', { class: 'areas', 'aria-label': 'Where it looks' }, t.hunt.areas.map((a) => h('li', { key: a.id, 'data-state': a.state },
    h('span', { class: 'area-name' }, a.name), h('span', { class: 'dim' }, live(t) || a.state === 'done' || a.state === 'cut' ? AREA[a.state] || a.state : a.rounds ? 'Looked through in part' : 'Not looked at', a.finds > 0 && `, ${count(a.finds, 'find')}`), a.note && h('span', { class: 'dim area-note' }, a.note))));
}

// What an ended hunt has left to do, and the button for it.
function more(t, open) {
  const unread = t.hunt.areas.filter((a) => a.state !== 'done').length;
  const begun = t.hunt.areas.length > 0;
  if ((!open && !unread && begun) || t.state === 'failed') return null;
  const also = `up to ${t.hunt.minutes} more minutes${t.hunt.usd ? `, or $${t.hunt.usd} more` : ''}`;
  return h('section', { class: 'bug more-hunt' },
    h('p', null, [open > 0 && `${count(open, 'find')} ${open === 1 ? 'is' : 'are'} not checked yet, so nobody knows whether ${open === 1 ? 'it is' : 'they are'} true.`, unread > 0 && 'There is more of the project to look at.', !begun && 'It was stopped before it began.'].filter(Boolean).join(' ')),
    open > 0 && h('details', { class: 'steps' }, h('summary', null, 'Show what is not checked'), t.hunt.bugs.filter((b) => b.state === 'new').map((b) => h('p', { key: b.id }, b.title, ' ', where(b)))),
    can('member') && h('div', { class: 'answers' }, button(ui.goingOn ? 'Starting…' : 'Let it go on', busy('goingOn', () => attempt(() => api.post(`/api/tasks/${encodeURIComponent(t.id)}/retry`))), { class: 'btn', disabled: !!ui.goingOn, 'data-test': 'go-on' }), h('span', { class: 'dim' }, also)));
}

export function huntView(t) {
  const all = details(t);
  const fixed = fixes(t);
  const good = all.filter((b) => b.state === 'proven').sort(byWeight).concat(all.filter((b) => b.state === 'likely').sort(byWeight));
  const open = all.filter((b) => b.state === 'new').length;
  const free = good.filter((b) => b.state === 'proven' && !fixed.has(b.id));
  const on = live(t);
  return h('div', { class: 'hunt' },
    on && h('p', { class: 'pulse', role: 'status' }, open ? `Checking ${count(open, 'find')}. Only what holds up is listed here.` : good.length ? 'Still looking' : 'Looking. Finds are listed here once they are checked.'),
    good.length > 0 && h('div', { class: 'hunt-top' }, h('h2', null, `${count(good.length, 'bug')}${on ? ' so far' : ''}`),
      free.length > 1 && can('member') && button(ui.fixAll ? 'Starting…' : `Fix the ${free.length} proven ones`, busy('fixAll', () => fix(t, free.slice(0, 20).map((b) => b.id))), { class: 'btn', disabled: !!ui.fixAll, 'data-test': 'fix-all' })),
    good.map((b) => bug(t, b, fixed)),
    !on && more(t, open),
    !good.length && !open && t.state === 'found' && h('p', { class: 'note' }, all.length ? 'Nothing that was found held up when it was checked. That is good news about this code, though not a promise that it has no bugs.' : 'Nothing was found. That is good news about this code, though not a promise that it has no bugs.'),
    aside(t, all.filter((b) => b.state === 'aside'), fixed));
}
