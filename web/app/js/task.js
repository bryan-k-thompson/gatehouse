// One task: what the agent is doing, what it asks, the change, and the gate.
import * as api from './api.js';
import { h, redraw } from './dom.js';
import { S, attempt, away, can, groups, isMe, loadDiff, openTask, pressed, project, silent, runner } from './store.js';
import { busy, button, scrollTo, set, submits, ui } from './parts.js';
import { approveBox, askSlip, evidence, gatePanel, silentSlip } from './gate.js';
import { diffView } from './diff.js';
import { areas, huntView } from './hunt.js';
import { story } from './story.js';
import { ago, agentName, costOf, count, short } from './words.js';

// ---- Talking to it ----

function composer(t) {
  if (!can('member') || t.hunt) return null;
  const a = agentName(t.agent);
  const kind = { working: 'message', waiting: 'message', queued: 'message', ready: 'sendback', failed: 'retry', stopped: 'retry' }[t.state];
  if (!kind) return null;
  const label = { message: `Tell ${a} something`, sendback: 'Ask for changes', retry: 'Try again' }[kind];
  const send = busy('sending', async () => {
    const text = (ui.say || '').trim();
    if (!text && kind !== 'retry') return document.getElementById('say').focus();
    const id = encodeURIComponent(t.id);
    // A retry carries no words of its own, so a note goes back as a request for changes.
    const r = await attempt(() => (kind === 'retry' && text ? api.post(`/api/tasks/${id}/sendback`, { text }) : api.post(`/api/tasks/${id}/${kind}`, text ? { text } : {})));
    if (r) { ui.say = ''; ui.tab = 'story'; }
  });
  return h('form', { class: 'composer', onkeydown: (e) => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) send(e); } },
    h('label', { for: 'say' }, label),
    h('div', { class: 'composer-row' },
      h('textarea', { id: 'say', class: 'input', rows: 2, value: ui.say || '', placeholder: { message: 'It reads this while it works', sendback: 'What should be different?', retry: 'Anything it should know this time? (optional)' }[kind], oninput: (e) => { ui.say = e.target.value; } }),
      h('button', { class: 'btn', disabled: !!ui.sending, ...submits(send) }, ui.sending ? 'Sending…' : kind === 'message' ? 'Send' : kind === 'sendback' ? 'Send back' : 'Try again')));
}

const again = (t) => button('Carry on', () => attempt(() => api.post(`/api/tasks/${encodeURIComponent(t.id)}/retry`)), { class: 'btn main' });

const LIVE = ['queued', 'working', 'waiting', 'checking', 'review'];

const about = (n) => (n < 1e6 ? `about ${Math.round(n / 1000)} thousand` : `about ${n < 1e7 ? Math.round(n / 1e5) / 10 : Math.round(n / 1e6)} million`);

export function task(route) {
  const id = route.id;
  openTask(id, route.at);
  const t = S.tasks.get(id);
  if (!t) return h('div', { class: 'page' }, h('h1', { tabindex: '-1' }, S.open?.error ? 'That task is not here' : 'Opening…'), S.open?.error && h('p', { class: 'intro' }, S.open.error), h('a', { class: 'btn', href: '#/' }, 'Back to the board'));

  const hasChange = !!t.head && t.state !== 'queued';
  const tab = ui.tab || (t.hunt ? 'bugs' : '') || (t.state === 'ready' && hasChange && !route.at ? 'change' : 'story');
  if (tab === 'change' || t.state === 'ready') loadDiff(t); // the approve box has to know about files that cannot be shown
  const o = S.open;
  const machine = runner(t.runner);
  const cost = costOf(t, (o?.pages || []).flatMap((p) => p.events));
  const toFinding = (f) => {
    set('tab', 'change');
    setTimeout(() => {
      const box = [...document.querySelectorAll('.file')].find((x) => x.querySelector('.path')?.textContent === f.file);
      if (box) { box.open = true; scrollTo([...box.querySelectorAll('.finding')].find((x) => x.textContent.includes(f.text.split('`')[0])) || box); }
    }, 120);
  };
  const tabs = t.hunt ? [['bugs', 'Bugs'], ['story', 'What happened']] : [['story', 'What happened'], ...(hasChange ? [['change', 'The change']] : [])];
  const other = tabs.find(([k]) => k !== tab)?.[0];
  const hunt = t.from && S.tasks.get(t.from.hunt);
  const rest = groups().you.filter((x) => x.id !== t.id);
  const next = rest[0];
  const asks = t.state === 'waiting' ? t.asks : [];

  return h('div', { class: 'task', 'data-held': t.state === 'ready' && !t.can_approve && !pressed(t), 'data-state': t.state, 'data-task': t.id },
    h('header', { class: 'task-head' },
      h('div', { class: 'task-top' }, h('a', { href: '#/', class: 'back' }, 'Board'), next && h('a', { class: 'next', href: `#/task/${encodeURIComponent(next.id)}` }, `${count(rest.length, 'more needs', 'more need')} you`)),
      h('h1', { tabindex: '-1' }, t.title),
      h('p', { class: 'dim' }, `${agentName(t.agent)}${t.model ? ` (${t.model})` : ''} in ${t.project_name || project(t.project)?.name}${machine ? `, on ${machine.name}` : ''}. Started ${isMe(t.created_by) ? 'by you ' : t.starter_name ? `by ${t.starter_name} ` : ''}${ago(t.created_at)}.`, t.from && [' It repairs a bug that ', h('a', { href: `#/task/${encodeURIComponent(t.from.hunt)}` }, hunt ? `“${hunt.title}”` : 'a hunt'), ' found.'])),
    silent(t) && can('member') ? h('div', { class: 'card', 'data-turn': true }, silentSlip(t)) : away(t) && !['merged', 'found', 'stopped'].includes(t.state) && h('p', { class: 'note bad' }, machine ? `${machine.name} is out of touch. This picks up by itself when it is back, and anything you send now waits for it.` : 'The machine that was doing this is no longer connected. Connect it again to carry on.'),
    asks.length > 0 && h('div', { class: 'card asks', 'data-turn': true }, asks.map((a) => askSlip(t, a))),
    t.state === 'failed' && h('div', { class: 'card', 'data-turn': true }, h('section', { class: 'slip' }, h('h2', null, t.hunt ? 'The hunt could not go on' : `${agentName(t.agent)} could not finish`), h('p', null, t.reason || 'It stopped without saying why.'),
      t.hunt && can('member') && h('div', { class: 'answers' }, again(t)))),
    h('div', { class: 'task-cols' },
      h('div', { class: 'task-main' },
        tabs.length > 1 && h('div', { class: 'tabs', role: 'tablist', 'aria-label': 'About this task', onkeydown: (e) => { if (e.key === 'ArrowRight' || e.key === 'ArrowLeft') { set('tab', other); requestAnimationFrame(() => document.querySelector('[role=tab][aria-selected=true]')?.focus()); } } },
          tabs.map(([k, n]) => h('button', { type: 'button', role: 'tab', id: `tab-${k}`, 'aria-selected': String(tab === k), tabindex: tab === k ? '0' : '-1', 'aria-controls': 'tab-panel', onclick: () => set('tab', k) }, n))),
        h('div', { id: 'tab-panel', ...(tabs.length > 1 && { role: 'tabpanel', 'aria-labelledby': `tab-${tab}` }) },
          tab === 'bugs' ? huntView(t) : tab === 'story' ? story(t)
            : o.diffError ? h('div', { class: 'note bad' }, h('p', null, o.diffError), button('Try again', () => { o.diffHead = null; redraw(); }, { class: 'btn small' }))
              : o.diff ? diffView(o.diff, t.review, machine?.name) : h('p', { class: 'note', role: 'status' }, `Fetching the change from ${machine?.name || 'the machine'}…`)),
        composer(t)),
      h('aside', { class: 'task-side' },
        t.hunt ? h('section', { class: 'hunt-side' }, h('h2', null, t.state === 'found' ? t.reason : 'Where it looks'), areas(t), h('p', { class: 'hint' }, 'A hunt only looks. It changes nothing in your project.')) : gatePanel(t, toFinding),
        (t.head || t.hunt) && h('dl', { class: 'facts' },
          cost && [h('dt', null, 'Cost so far'), h('dd', null, cost.sum), cost.notes.length > 0 && h('dd', { class: 'fact-note', 'data-test': 'cost-note' }, cost.notes.join(' '))],
          (t.usage?.input_tokens + t.usage?.output_tokens) > 0 && [h('dt', null, 'Words read and written'), h('dd', null, about((t.usage.input_tokens + t.usage.output_tokens) * 0.75))],
          t.hunt && [h('dt', null, 'Ends after'), h('dd', null, `${t.hunt.minutes} minutes${t.hunt.usd ? `, or $${t.hunt.usd}` : ''}`)],
          t.head && [h('dt', null, 'Version'), h('dd', null, h('code', null, short(t.head)))],
          t.tries > 1 && [h('dt', null, 'Tries'), h('dd', null, String(t.tries))]),
        can('member') && LIVE.includes(t.state) && button(t.hunt ? 'Stop this hunt' : 'Stop this task', () => attempt(() => api.post(`/api/tasks/${encodeURIComponent(t.id)}/stop`)), { class: 'btn quiet' }))),
    S.phone && t.state === 'ready' && (t.can_approve || pressed(t)) && h('div', { class: 'bar' }, h('div', { class: 'bar-in' }, h('p', null, evidence(t)), approveBox(t))));
}
