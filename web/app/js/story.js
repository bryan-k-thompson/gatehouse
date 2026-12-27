// The story of a task: its events told as a person would tell them, a piece of it at a time.
import { h, memo, redraw } from './dom.js';
import { S, attempt, isMe, readAnew, readOlder, readOn } from './store.js';
import { busy, button, set, ui } from './parts.js';
import { serious } from './gate.js';
import { inline, prose } from './text.js';
import { agentName, brief, clock, count, short, size, when } from './words.js';

// "Running npm test" and then "Ran npm test" are the same step.
const object = (s) => (s.summary || '').replace(/^(Did not work:|Could not \S+|\S+)\s*/, '');
const ends = (d, s) => d.status !== 'started' && s.status === 'started' && s.name === d.name && (!d.summary || object(s) === object(d));
const STEPS = 200; // in one group
const LONG = 8000; // letters of one text that are shown until it is opened: some from its start, more from its end
const START = 2500;

// Neighbouring steps are gathered into one line that opens. A step's start and end count once.
// Each chapter is {id, from, e} or {id, from, steps}; from is where in events it begins. next is what follows events.
function chapters(events, next = []) {
  const out = [];
  let group = null;
  const drop = () => { group.steps.pop(); if (!group.steps.length) out.pop(); };
  events.forEach((e, from) => {
    const d = e.data || {};
    if (e.kind === 'agent.usage') return;
    if (e.kind === 'agent.tool') {
      if (!group || group.steps.length >= STEPS) out.push(group = { id: e.id, from, steps: [], v: 0 });
      const open = group.steps.findLastIndex((s) => ends(d, s));
      if (open >= 0) { group.steps[open] = { ...group.steps[open], ...d, summary: d.summary || group.steps[open].summary }; group.v++; } else group.steps.push(d);
      return;
    }
    if (e.kind === 'task.state' && (d.state === 'waiting' || (d.state === 'merged' && /^Merged into \S+\.$/.test(d.reason || 'Merged into x.')) || (!d.reason && ['working', 'merging', 'queued'].includes(d.state)))) return;
    if (e.kind === 'hunt.area' && !['done', 'cut'].includes(d.state)) return;
    // A step that has to ask first has not run yet; the question itself says what it is.
    if (e.kind === 'ask.opened' && group?.steps.at(-1)?.status === 'started') drop();
    if (e.kind === 'review.done' && d.agent === 'none' && out.at(-1)?.e?.data?.state === 'review') out.pop();
    group = null;
    out.push({ id: e.id, from, e });
  });
  const after = next.find((e) => e.kind === 'agent.tool')?.data;
  if (group && after && ends(after, group.steps.at(-1))) drop();
  return out;
}

function tally(steps) {
  const n = new Map();
  for (const s of steps.filter((x) => x.status !== 'error')) { const verb = (s.summary || s.name || '').split(/\s/)[0]; n.set(verb, (n.get(verb) || 0) + 1); }
  return [...n].slice(0, 4).map(([v, c]) => (c === 1 && n.size === 1 ? steps[0].summary : `${v} ${c}`)).join(', ');
}

function steps(g, live) {
  if (live) return h('div', { class: 'steps live' }, g.steps.slice(-5).map((s, i, a) => h('p', { class: i === a.length - 1 && s.status === 'started' ? 'step now' : `step ${s.status}` }, s.summary || s.name)),
    g.steps.length > 5 && h('p', { class: 'dim' }, `and ${count(g.steps.length - 5, 'earlier step')}`));
  const bad = g.steps.filter((s) => s.status === 'error').length;
  if (g.steps.length === 1) return h('div', { class: 'steps' }, h('p', { class: `step ${g.steps[0].status}` }, g.steps[0].summary || g.steps[0].name));
  const key = `all-${g.id}`;
  return h('details', { class: 'steps', open: !!ui[key], ontoggle: (e) => { if (!!ui[key] !== e.target.open) set(key, e.target.open); } }, h('summary', null, count(g.steps.length, 'step'), h('span', { class: 'dim' }, ` ${[tally(g.steps), bad && `${bad} did not work`].filter(Boolean).join(', ')}`)),
    ui[key] && g.steps.map((s) => h('p', { class: `step ${s.status}` }, s.summary || s.name)));
}

function told(e) {
  const text = e.data?.text || '';
  const key = `all-${e.id}`;
  if (text.length <= LONG || ui[key]) return prose(text);
  return [prose(text.slice(0, START)), button(`Show the middle (${(text.length - LONG).toLocaleString()} more letters)`, () => set(key, true), { class: 'btn small' }), prose(text.slice(START - LONG))];
}

const who = (a) => (a?.type === 'user' ? (isMe(a.id) ? 'You' : a.name || 'Someone') : a?.type === 'agent' ? agentName(a.id) : '');
const line = (cls, e, ...kids) => h('p', { class: `line ${cls}` }, h('span', null, kids), h('a', { href: `#/task/${encodeURIComponent(e.task)}/at/${encodeURIComponent(e.id)}`, title: `${when(e.at)}. A link to this moment` }, h('time', { datetime: e.at }, clock(e.at))));
const ANSWERS = { expired: 'did not answer before the agent stopped, so it may ask again', allow: 'allowed it once', allow_always: 'said always allow it', deny: 'said no' };

function chapter(e, t) {
  const d = e.data || {};
  switch (e.kind) {
    case 'task.created': return h('div', { class: 'said' }, h('p', { class: 'who' }, `${isMe(e.actor?.id) ? 'You' : e.actor?.name || t.starter_name || 'Someone'} asked`), prose(S.open?.prompt || d.prompt || t.prompt));
    case 'agent.text': return h('div', { class: 'told' }, told(e));
    case 'user.message': return h('div', { class: 'said' }, h('p', { class: 'who' }, `${who(e.actor)} said`), told(e));
    case 'ask.opened': {
      const start = brief(d.detail);
      const asked = line('', e, `${agentName(t.agent)} asked: `, d.short ? `run ${d.short}` : d.kind === 'permission' ? h('code', null, start) : start);
      return start === (d.detail || '').trim() ? asked : [asked, h('details', { class: 'steps' }, h('summary', null, 'Show the question'), h('pre', { class: 'command', tabindex: '0', 'aria-label': 'The question' }, h('code', null, d.detail)))];
    }
    case 'agent.cut': return h('p', { class: 'line cut' }, d.bytes ? `${size(d.bytes)} of what the agent printed was left out here (${count(d.pieces, 'piece')}).` : 'Some of what the agent printed was left out here.');
    case 'ask.answered': return line('', e, `${who(e.actor) || 'Someone'} ${ANSWERS[d.choice] || `answered: ${[d.choice, d.text].filter(Boolean).join('. ')}`}`, ANSWERS[d.choice] && d.text ? `: ${d.text}` : '');
    case 'check.done': return line(d.ok ? 'pass' : 'fail', e, d.ok ? `Check passed: ${d.name}` : `${d.not_run ? 'Check could not run' : 'Check failed'}: ${d.name}`, ' on ', h('code', null, short(d.head)));
    case 'review.done': return d.agent === 'none' ? line('', e, 'The second look is turned off, so no other agent read this') : line(d.complete && !(d.findings || []).some(serious) ? 'pass' : 'fail', e, `${agentName(d.agent)} read the change: `, d.complete ? (d.findings?.length ? count(d.findings.length, 'note') : 'nothing wrong') : 'it could not finish');
    case 'gate.approved': return line('pass', e, `${who(e.actor)} approved `, h('code', null, short(d.head)), d.override ? `, with a reason: ${d.override}` : '');
    case 'gate.void': return line('fail', e, `${d.old_head === d.new_head ? 'The approval no longer counts, though the code did not change.' : 'The code changed after the approval, so it no longer counts.'} It has to be approved again.`);
    case 'gate.refused': return line('fail', e, `Not merged: ${(d.why || []).join(' ')}`);
    case 'gate.merged': return line('pass', e, `Merged into ${d.base} as `, h('code', null, short(d.commit)));
    case 'hunt.area': return d.state === 'done' ? line('pass', e, `${d.name}: looked through, ${d.finds ? count(d.finds, 'find') : 'nothing found'}`) : line('fail', e, `${d.name}: cut short. ${d.note || ''}`);
    case 'hunt.bug': return line(d.state === 'proven' || d.state === 'likely' ? 'fail' : '', e, { new: 'Found, to be checked: ', proven: 'Proven: ', likely: 'Likely: ', aside: 'Set aside: ' }[d.state], d.title);
    case 'task.state': {
      const text = d.reason || { checking: "Running the project's checks", review: 'A second agent is reading the change', ready: 'Ready for a person to decide', failed: 'Could not finish', stopped: 'Stopped' }[d.state];
      return text ? line(d.state === 'failed' ? 'fail' : '', e, inline(text)) : null;
    }
    default: return null;
  }
}

// ---- Which part of the story is drawn ----

// Only a stretch of a long story is on the page at a time: from the chapter S.open.from to S.open.to, or to the newest.
const FEW = 20000; // about how much is drawn when a task is opened
const PART = 60000; // and how much one press of a button brings
const MOST = PART * 3;
const bulk = (c) => 1000 + Math.min(LONG, c.e?.data?.text?.length || 0);

function whole(o) {
  return o.pages.flatMap((p, i) => {
    const next = o.pages[i + 1]?.events;
    if (p.told !== p.events || p.next !== next?.[0]) Object.assign(p, { told: p.events, next: next?.[0], list: chapters(p.events, next) });
    return p.list;
  });
}
const placeOf = (list, id) => (id ? list.findIndex((c) => c.id === id) : -1);
function back(list, i, room) { while (i > 0 && (room -= bulk(list[i - 1])) >= 0) i--; return i; }
function on(list, i, room) { while (i < list.length && (room -= bulk(list[i])) >= 0) i++; return i; }
const tooMuch = (list, start, end) => on(list, start, MOST) < end;

// stretch says what to draw. New chapters join at the end until there are too many. Then the old ones leave, but only
// if the reader has passed them; otherwise the newest stay out until asked for.
function stretch(o, list, reading) {
  let start = placeOf(list, o.from);
  let end = placeOf(list, o.to) + 1 || list.length;
  if (start < 0 || start >= end) start = back(list, end, FEW);
  if (!o.to && tooMuch(list, start, end)) {
    const recent = back(list, end, PART);
    if (!reading || placeOf(list, reading) >= recent) start = recent;
    else end = on(list, start, MOST);
  }
  return keep(o, list, start, end);
}
function keep(o, list, start, end) {
  o.from = list[start]?.id;
  o.upto = list[end - 1]?.id;
  o.to = end < list.length ? o.upto : '';
  return [start, end];
}

async function earlier() {
  const o = S.open;
  if (placeOf(whole(o), o.from) === 0 && !(await attempt(readOlder))) return;
  const list = whole(o);
  const at = placeOf(list, o.from);
  const start = back(list, at, PART);
  const end = placeOf(list, o.upto) + 1;
  o.pressed = true;
  keep(o, list, start, tooMuch(list, start, end) ? on(list, start, MOST) : end);
}
async function later() {
  const o = S.open;
  o.to = o.upto;
  if (o.behind && whole(o).at(-1).id === o.to) await readOn();
  const list = whole(o);
  const start = placeOf(list, o.from);
  const end = on(list, placeOf(list, o.to) + 1, PART);
  keep(o, list, tooMuch(list, start, end) ? back(list, end, MOST) : start, end);
}
async function newest() {
  const o = S.open;
  if (o.behind) await readAnew();
  Object.assign(o, { from: '', to: '', upto: '', go: () => document.getElementById('story-end')?.scrollIntoView({ block: 'end' }) });
  redraw();
}

// lead draws the part around the moment a link points at, marks it, and brings it into view.
function lead(o, list) {
  const page = o.pages.find((p) => p.events.some((e) => e.id === o.here));
  const i = page.events.findIndex((e) => e.id === o.here);
  const c = page.list.findLast((x) => x.from <= i) || page.list[0] || list[0];
  o.here = '';
  if (!c) return;
  o.mark = c.id;
  const at = list.indexOf(c);
  keep(o, list, back(list, at, PART / 2), Math.max(at + 1, on(list, at, PART / 2)));
  o.go = () => {
    const el = document.querySelector('.chapter.marked');
    el?.focus({ preventScroll: true });
    el?.scrollIntoView({ block: el.offsetHeight > innerHeight / 2 ? 'start' : 'center' });
  };
}

// The chapter at the top of the window stays where it is when others come or go above it.
function reader() {
  for (const el of document.querySelectorAll('.story > .chapter')) {
    const { top, bottom } = el.getBoundingClientRect();
    if (bottom > 0) return top < innerHeight ? { el, top } : null;
  }
  return null;
}
function settle(o, was) {
  if (o.go) { o.go(); o.go = null; } else if (was?.el.isConnected) {
    const moved = was.el.getBoundingClientRect().top - was.top;
    if (moved && (scrollY > 0 || o.pressed)) scrollBy(0, moved);
  }
  o.pressed = false;
}

export function story(t) {
  const o = S.open;
  const list = whole(o);
  const was = reader();
  if (o.here) lead(o, list);
  const [start, end] = stretch(o, list, was?.el.dataset.id);
  const part = list.slice(start, end);
  const live = t.state === 'working';
  const newer = o.to || o.behind;
  const older = start > 0 || o.more;
  queueMicrotask(() => settle(o, was)); // after this drawing is on the page, before anyone sees it
  return h('div', { class: 'story' },
    o.finding && h('p', { class: 'note', role: 'status' }, 'Looking for the moment this link points at…'),
    o.missing && h('p', { class: 'note bad', role: 'status' }, 'The moment this link points at is not in the story any more. This is the newest part.'),
    (older || newer) && h('div', { class: 'turn-page' },
      older && button(ui.older ? 'Loading…' : 'Show earlier', busy('older', earlier), { class: 'btn small' }),
      button('Go to the newest', busy('newest', newest), { class: 'btn small quiet' })),
    part.map((c, i) => {
      const now = live && !newer && start + i === list.length - 1;
      const cls = `chapter${c.id === o.mark ? ' marked' : ''}`;
      const all = ui[`all-${c.id}`];
      const id = { 'data-id': c.id, class: cls, tabindex: c.id === o.mark ? '-1' : null };
      return c.steps
        ? memo(c.id, [c.steps.length, c.v, now, cls, all], () => h('div', id, steps(c, now)))
        : memo(c.id, [c.e, o.prompt, cls, all], () => h('div', id, chapter(c.e, t)));
    }),
    newer && h('div', { class: 'turn-page' }, button(ui.later ? 'Loading…' : 'Show later', busy('later', later), { class: 'btn small' }), button('Go to the newest', busy('newest', newest), { class: 'btn small quiet' })),
    o.loading && !list.length && h('p', { class: 'note', role: 'status' }, 'Loading…'),
    o.error && h('p', { class: 'note bad' }, o.error),
    live && h('p', { class: 'pulse', role: 'status' }, t.hunt ? 'The hunt is on' : `${agentName(t.agent)} is working`),
    h('div', { id: 'story-end' }));
}
