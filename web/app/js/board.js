// The board: what waits for a person first, then what is running, then what is done.
import * as api from './api.js';
import { h, memo } from './dom.js';
import { S, attempt, away, can, fetched, groups, isMe, silent } from './store.js';
import { button, set, ui } from './parts.js';
import { arm, askSlip, evidence, serious, silentSlip } from './gate.js';
import { ago, agentName, count, numberWord, stateLine, stateWord } from './words.js';
import { inline } from './text.js';
import { firstRun } from './new.js';

const SLIPS = 6;
const DONE = 25;
const link = (t) => `#/task/${encodeURIComponent(t.id)}`;

const over = (t) => ['merged', 'found', 'stopped'].includes(t.state);

function row(t) {
  const line = stateLine(t);
  return h('a', { class: 'row', href: link(t), 'data-nav': true, 'data-state': t.state, 'data-hunt': !!t.hunt, 'data-task': t.id },
    h('span', { class: 'row-title' }, t.title),
    h('span', { class: 'row-line' }, line.split('\n')[0].slice(0, 200)),
    h('span', { class: 'row-where' }, `${agentName(t.agent)} in ${t.project_name || t.project}`),
    !t.hunt && !over(t) && arm(t),
    h('span', { class: 'row-state' }, away(t) && !over(t) ? 'Out of touch' : stateWord[t.state] || t.state),
    h('span', { class: 'row-time' }, ago(t.updated_at)));
}
const rows = (list) => h('div', { class: 'rows' }, list.map((t) => memo(t.id, [t, S.tick, away(t)], () => row(t))));

function slip(t) {
  const head = h('div', { class: 'slip-head' }, h('h2', null, h('a', { href: link(t), 'data-nav': true }, t.title)), h('span', { class: 'dim' }, `${t.project_name || t.project} · ${ago(t.updated_at)}`));
  if (t.state === 'waiting' && t.asks.length) return h('article', { class: 'card', key: t.id, 'data-state': t.state, 'data-task': t.id }, head, t.asks.map((a) => askSlip(t, a, 'h3')));
  if (silent(t)) return h('article', { class: 'card', key: t.id, 'data-state': t.state, 'data-task': t.id }, head, silentSlip(t, 'h3'));
  const failed = t.checks.filter((c) => !c.ok);
  const bad = (t.review?.findings || []).find(serious);
  if (t.state === 'failed') {
    return h('article', { class: 'card', key: t.id, 'data-state': t.state, 'data-task': t.id }, head,
      h('section', { class: 'slip' }, h('h3', null, t.hunt ? 'The hunt could not go on' : `${agentName(t.agent)} could not finish`), h('p', null, t.reason || 'It stopped without saying why. Open it to see its last words.'),
        h('div', { class: 'answers' }, button('Try again', () => attempt(() => api.post(`/api/tasks/${encodeURIComponent(t.id)}/retry`)), { class: 'btn main' }), h('a', { class: 'btn', href: link(t) }, 'See what happened'))));
  }
  const good = t.can_approve;
  return h('article', { class: 'card', key: t.id, 'data-state': t.state, 'data-task': t.id }, head,
    h('section', { class: 'slip' },
      h('h3', null, good ? 'Ready for your approval' : failed.length ? `${count(failed.length, 'check')} failed` : bad ? 'The second look found something serious' : 'Needs a decision'),
      h('p', null, good ? evidence(t)
        : bad ? inline(bad.text) : (t.blockers || []).join(' ')),
      h('div', { class: 'answers' }, h('a', { class: 'btn main', href: link(t) }, good ? 'Read it and approve' : 'Open it'))));
}

function headline(n, running, others) {
  if (n) return `${numberWord(n)} ${n === 1 ? 'task needs' : 'tasks need'} you`;
  if (others) return `${numberWord(others)} waiting for someone else`;
  if (running) return 'Nothing needs you';
  return 'All quiet';
}

function filters() {
  const names = [...new Map([...S.tasks.values()].map((t) => [t.project, t.project_name || t.project])).entries()];
  return h('div', { class: 'filters', role: 'search' },
    h('input', { id: 'search', class: 'input', type: 'search', placeholder: 'Find a task', 'aria-label': 'Find a task', value: ui.q || '', oninput: (e) => set('q', e.target.value) }),
    names.length > 1 && h('select', { class: 'input', 'aria-label': 'Project', onchange: (e) => set('project', e.target.value) },
      h('option', { value: '', selected: !ui.project }, 'Every project'), names.map(([id, n]) => h('option', { value: id, key: id, selected: ui.project === id }, n))),
    S.me.mode === 'team' && h('label', { class: 'tick' }, h('input', { type: 'checkbox', checked: !!ui.mine, onchange: (e) => set('mine', e.target.checked) }), 'Only mine'));
}

export function board() {
  if (!S.tasks.size) return firstRun();
  const q = (ui.q || '').toLowerCase().trim();
  const on = q || ui.project || ui.mine;
  const g = groups(on && ((t) => (!q || `${t.title} ${t.project_name} ${t.agent} ${t.starter_name || ''}`.toLowerCase().includes(q)) && (!ui.project || t.project === ui.project) && (!ui.mine || isMe(t.created_by))));
  const n = g.you.length;
  const slips = ui.allSlips || n <= SLIPS + 2 ? g.you : g.you.slice(0, SLIPS);
  const down = S.runners.filter((r) => r.online === false);
  const total = g.you.length + g.others.length + g.running.length + g.done.length;

  return h('div', { class: 'board' },
    h('section', { class: 'yours', 'data-turn': n > 0, 'aria-labelledby': 'turn-title' },
      h('div', { class: 'wide' },
        h('h1', { id: 'turn-title', tabindex: '-1' }, headline(n, g.running.length, g.others.length)),
        !n && h('p', { class: 'intro' }, g.running.length ? `${count(g.running.length, 'agent')} at work. You will be asked when one needs you.` : 'No agent is working. Give one a job.'),
        n > 0 && h('div', { class: 'cards' }, slips.map(slip)),
        n > slips.length && button(`Show the other ${n - slips.length}`, () => set('allSlips', true), { class: 'btn' }))),
    h('div', { class: 'wide' },
      can('admin') && (fetched('/api/org').data?.usage?.notices || []).map((n) => h('p', { class: 'note bad', key: n }, n)),
      down.length > 0 && h('p', { class: 'note bad' }, `${down.map((r) => r.name).join(' and ')} ${down.length === 1 ? 'is' : 'are'} out of touch. What you see from there may be old. Work already started carries on or picks up when it is back.`),
      filters(),
      on && !total && h('p', { class: 'note' }, 'No task matches that.'),
      g.others.length > 0 && h('section', null, h('h2', null, 'Waiting for someone else'), rows(g.others)),
      g.running.length > 0 && h('section', null,
        h('div', { class: 'cols' }, h('h2', null, `Running`, h('span', { class: 'dim' }, ` ${g.running.length}`)), h('span', { class: 'key', 'aria-hidden': 'true' }, ['Write', 'Check', 'Second look', 'You', 'Merge'].map((x) => h('i', null, x)))),
        rows(g.running)),
      g.done.length > 0 && h('section', null, h('h2', null, 'Done', h('span', { class: 'dim' }, ` ${g.done.length}`)), rows(ui.allDone ? g.done : g.done.slice(0, DONE)),
        g.done.length > DONE && !ui.allDone && button(`Show the other ${g.done.length - DONE}`, () => set('allDone', true), { class: 'btn' }))));
}
