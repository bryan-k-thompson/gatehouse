// Starts the page: picks the screen, draws the frame around it, and listens to the keyboard.
import * as api from './api.js';
import { h, onRedraw, redraw, render } from './dom.js';
import { S, boot, can, dropCache, groups, openTask, startClocks, switchOrg } from './store.js';
import { set, ui } from './parts.js';
import { signedOut, invited, reset, teamless, theme, you } from './auth.js';
import { board } from './board.js';
import { newTask } from './new.js';
import { history as past, people, plan, projects, record } from './places.js';
import { task } from './task.js';
import { PRODUCT, ago, count } from './words.js';

const SCREENS = { '': board, new: newTask, task, projects, people, record, plan, history: past, you };
const TITLES = { '': 'Board', new: 'New task', projects: 'Projects', people: 'People', record: 'Record', plan: 'Plan', history: 'History', you: 'You' };

const initials = () => (S.me.user.name || '?').split(/\s+/).map((w) => w[0]).slice(0, 2).join('').toUpperCase();

let route = { name: '' }; // {name, id, at}: at is a moment in a task's story
function readRoute() {
  const [name = '', id = '', team = '', at = ''] = location.hash.replace(/^#\/?/, '').split('/');
  // A notification says which team its task belongs to, for people in more than one.
  if (name === 'task' && team && team !== 'at') {
    history.replaceState(null, '', `#/task/${id}`);
    if (!S.me) api.setOrg(team); else if (S.me.org?.id !== team && S.me.orgs?.some((o) => o.id === team)) switchOrg(team);
  }
  try { return { name, id: decodeURIComponent(id), at: team === 'at' ? decodeURIComponent(at) : '' }; } catch { return { name, id: '' }; }
}

const places = new Map();
let drawn = false;
function go() {
  places.set(route.name + route.id, scrollY);
  const next = readRoute();
  if (drawn && next.name === route.name && next.id === route.id) {
    if (next.at && next.at !== route.at) { route = next; ui.tab = 'story'; redraw(); }
    return;
  }
  route = next;
  for (const k in ui) if (!k.startsWith('ask-')) delete ui[k];
  dropCache();
  if (route.name !== 'task') openTask(null);
  draw();
  window.scrollTo(0, route.name ? 0 : places.get(route.name + route.id) || 0);
  if (drawn) document.querySelector('h1')?.focus({ preventScroll: true });
  drawn = true;
}

// ---- The frame ----

const mark = () => h('svg', { class: 'mark', viewBox: '0 0 32 32', 'aria-hidden': 'true' }, h('path', { class: 'mark-post', d: 'M5 12h7v17H5z' }), h('g', { class: 'mark-arm' }, h('path', { d: 'M4 14.500 27 4l2 4.500L8 18.500z' })));
const tab = (name, label) => h('a', { href: `#/${name}`, 'aria-current': route.name === name || (name === '' && route.name === 'task') ? 'page' : null }, label);

function shell(view, waiting) {
  const yours = (route.name === '' && (waiting > 0 || !S.tasks.size)) ;
  return h('div', { class: 'shell', 'data-turn': yours, 'data-screen': route.name || 'board' },
    h('a', { class: 'skip', href: '#main', onclick: (e) => { e.preventDefault(); const m = document.getElementById('main'); m.focus(); m.scrollIntoView(); } }, 'Skip to the page'),
    S.sample && h('div', { class: 'sample' }, h('p', null, h('strong', null, 'Sample.'), ' Everything here is made up, and nothing leaves this page.'), h('button', { type: 'button', class: 'link', onclick: () => { location.hash = '#/'; location.reload(); } }, 'Start over')),
    h('header', { class: 'top' }, h('div', { class: 'top-in' },
      h('a', { class: 'brand', href: '#/', 'aria-label': `${PRODUCT}, to the board` }, mark(), PRODUCT),
      h('nav', { class: 'nav', 'aria-label': 'Main' }, tab('', 'Board'), tab('projects', 'Projects'), S.me.mode === 'team' && tab('people', 'People'), tab('record', 'Record'), tab('history', 'History'), S.me.mode === 'team' && tab('plan', 'Plan')),
      can('member') && h('a', { class: 'btn main small', href: '#/new', 'data-test': 'new-task' }, 'New task'),
      h('a', { class: 'me', href: '#/you', 'aria-label': `${initials()}, you and your settings`, 'aria-current': route.name === 'you' ? 'page' : null }, initials()))),
    S.conn === 'lost' && h('p', { class: 'lost', role: 'alert' }, `Connection lost${S.tick && Date.now() - S.lostAt > 60000 ? ` ${ago(S.lostAt)}` : ''}. What you see may be old. Agents carry on without you, and this page catches up by itself.`),
    h('main', { id: 'main', tabindex: '-1' }, view),
    h('nav', { class: 'tabs-bottom', 'aria-label': 'Main' }, tab('', ['Board', waiting > 0 && h('b', { 'aria-label': `${waiting} need you` }, waiting)]), can('member') && tab('new', 'New task'), tab('record', 'Record'), tab('you', 'More')));
}

const KEYS = [['n', 'New task'], ['b', 'Board'], ['/', 'Find'], ['j  k', 'Next and previous'], ['Enter', 'Open'], ['1  2  3', 'Answer the first question'], ['a', 'Go to the Approve button'], ['?', 'This list']];
const help = () => h('dialog', { class: 'help', 'aria-labelledby': 'help-title', ref: (el) => { el.showModal(); }, onclose: () => set('help', false), onclick: (e) => { if (e.target.tagName === 'DIALOG') e.target.close(); } },
  h('h2', { id: 'help-title' }, 'Keyboard'), h('dl', null, KEYS.map(([k, n]) => [h('dt', null, k.split('  ').map((x) => h('kbd', null, x))), h('dd', null, n)])), h('button', { type: 'button', class: 'btn', onclick: (e) => e.target.closest('dialog').close() }, 'Close'));

let before = null;
function draw() {
  let view;
  let waiting = 0;
  if (S.signedOut) view = signedOut(route);
  else if (S.me && !S.me.org) view = route.name === 'invite' ? invited(route.id) : route.name === 'reset' ? reset(route.id) : teamless();
  else if (route.name === 'invite') view = invited(route.id);
  else if (route.name === 'reset') view = reset(route.id);
  else if (!S.me || !S.loaded) view = h('main', { class: 'door' }, h('div', { class: 'door-in' }, h('p', { class: 'word' }, PRODUCT), h('p', { role: 'status' }, S.bootError ? `${S.bootError} Trying again…` : 'Opening…')));
  else {
    waiting = groups().you.length;
    view = shell((SCREENS[route.name] || board)(route), waiting);
  }
  const t = route.name === 'task' && S.tasks.get(route.id);
  document.title = `${waiting ? `(${waiting}) ` : ''}${t ? t.title : TITLES[route.name] || 'Welcome'} · ${PRODUCT}`;
  if (before !== null && waiting > before) say(`${count(waiting, 'task needs', 'tasks need')} you`);
  if (waiting !== before && S.me) navigator.setAppBadge?.(waiting).catch(() => {});
  before = S.me ? waiting : null;
  render(document.getElementById('app'), h('div', null, view,
    h('p', { class: 'sr', role: 'status', id: 'said' }, said),
    h('div', { class: 'toasts', role: 'status', 'aria-live': 'polite' }, S.toast && h('p', { class: S.toast.bad ? 'toast bad' : 'toast' }, S.toast.text)),
    ui.help && help()));
  const top = document.querySelector('.shell[data-turn=true] .top') || document.body;
  document.querySelector('meta[name=theme-color]').content = getComputedStyle(top).backgroundColor;
}
let said = '';
const say = (text) => { said = text; };

// ---- Keyboard ----

function keys(e) {
  if (e.metaKey || e.ctrlKey || e.altKey || !S.me || ui.help) return;
  if (e.target.closest('input, textarea, select, [contenteditable]')) { if (e.key === 'Escape') e.target.blur(); return; }
  const move = (by) => {
    const all = [...document.querySelectorAll('[data-nav]')];
    const i = all.indexOf(document.activeElement);
    (all[i < 0 ? 0 : i + by] || document.activeElement).focus();
  };
  const answer = (n) => (document.activeElement.closest('[data-task]') || document).querySelector(`[data-choice="${n}"]`)?.click();
  const run = {
    n: () => { location.hash = '#/new'; }, b: () => { location.hash = '#/'; }, '/': () => document.getElementById('search')?.focus(),
    j: () => move(1), k: () => move(-1), 1: () => answer(1), 2: () => answer(2), 3: () => answer(3), '?': () => set('help', true),
    a: () => { const b = document.querySelector('[data-test^=approve]'); b?.scrollIntoView({ block: 'center' }); b?.focus(); },
  }[e.key];
  if (run) { e.preventDefault(); run(); }
}

// ---- Start ----

async function start() {
  theme.apply();
  api.keepKey();
  onRedraw(draw);
  const q = new URLSearchParams(location.search);
  if (q.has('sample') || window.GATEHOUSE_SAMPLE) {
    const { createSample } = await import('./sample.js');
    S.sample = true;
    api.setTransport(createSample({ many: Number(q.get('many')) || 0, speed: Number(q.get('speed')) || 1, scene: q.get('scene') || '' }));
  } else if ('serviceWorker' in navigator) {
    navigator.serviceWorker.register('sw.js').catch(() => {});
    navigator.serviceWorker.addEventListener('message', (e) => { if (typeof e.data?.open === 'string') location.hash = e.data.open; });
  }
  S.phone = matchMedia('(max-width: 899px)').matches;
  matchMedia('(max-width: 899px)').addEventListener('change', (e) => { S.phone = e.matches; redraw(); });
  addEventListener('hashchange', go);
  addEventListener('keydown', keys);
  startClocks();
  go();
  boot();
}
start();
