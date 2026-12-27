// Giving an agent a job: the first screen a newcomer sees, and the New task screen.
import * as api from './api.js';
import { h } from './dom.js';
import { S, attempt, can, project, runner, toast } from './store.js';
import { busy, button, choice, copyable, field, input, page, set, submits, ui } from './parts.js';
import { agentName, count } from './words.js';
import { connectMachine } from './places.js';

const IDEAS = [
  ['Fix a bug', 'The date on receipts is one day late for people west of London. Find out why, fix it, and add a test that would have caught it.'],
  ['Add a test', 'Find an important part of this project that has no test, and write a small, clear one for it.'],
  ['Tidy up', 'Find one piece of code that is hard to follow and make it simpler, without changing what it does.'],
];

const store = {
  get(k) { try { return localStorage.getItem(k) || ''; } catch { return ''; } },
  set(k, v) { try { localStorage.setItem(k, v); } catch { /* storage is blocked; the draft lasts until reload */ } },
};

const ready = (a) => a.installed && a.signed_in;

// The first line, cut at a word, is title enough.
export function titleOf(prompt) {
  const line = prompt.trim().split('\n')[0].replace(/\s+/g, ' ');
  const first = line.match(/^.{12,}?[.!?](?=\s|$)/)?.[0] || line;
  if (first.length <= 80) return first.replace(/[.]$/, '');
  return first.slice(0, 80).replace(/\s+\S*$/, '') + '…';
}

function defaults() {
  ui.prompt ??= store.get('draft');
  const last = store.get('last-project');
  if (!project(ui.project)) ui.project = (project(last) || S.projects[0])?.id;
  const m = machineOf(project(ui.project));
  const agents = (m?.agents || []);
  if (!agents.some((a) => a.name === ui.agent && ready(a))) {
    const real = agents.filter(ready).sort((a, b) => (a.name === 'demo') - (b.name === 'demo'));
    ui.agent = (real.find((a) => a.name === store.get('last-agent')) || real[0])?.name;
  }
  // How much it asks is remembered for each project apart: what is fine in one is not in another.
  // A choice made just now stays when another project is picked.
  if (!ui.modePicked && ui.modeOf !== ui.project) { ui.modeOf = ui.project; ui.mode = store.get(`mode-${ui.project}`) === 'auto' ? 'auto' : 'ask'; }
  return { p: project(ui.project), m, agents };
}

const machineOf = (p) => p && (runner(p.runner) || S.runners.find((r) => (r.projects || []).some((x) => x.id === p.id)) || S.runners[0]);

const TIMES = [[15, 'A quick look'], [45, 'A good look'], [120, 'A long look']];
const LIMITS = [[5, '$5'], [20, '$20'], [0, 'No limit']];

const hunt = busy('starting', async () => {
  const p = project(ui.project);
  const focus = (ui.focus || '').trim();
  const t = await attempt(() => api.post('/api/tasks', {
    project: ui.project, title: focus ? `Bug hunt: ${titleOf(focus)}` : `Bug hunt in ${p.name}`, prompt: focus, agent: ui.agent, model: ui.model || '', reviewer: ui.reviewer || '',
    runner: machineOf(p)?.id || '', hunt: { minutes: ui.minutes, usd: ui.usd },
  }));
  if (!t?.id) return;
  store.set('last-project', ui.project);
  store.set('last-agent', ui.agent);
  S.tasks.set(t.id, t);
  location.hash = `#/task/${encodeURIComponent(t.id)}`;
});

const start = busy('starting', async () => {
  const prompt = (ui.prompt || '').trim();
  if (!prompt) { toast('Say what should be done first.', true); document.getElementById('prompt')?.focus(); return; }
  const t = await attempt(() => api.post('/api/tasks', {
    project: ui.project, title: titleOf(prompt), prompt, agent: ui.agent, mode: ui.mode,
    model: ui.model || '', base: ui.base || '', reviewer: ui.reviewer || '', runner: machineOf(project(ui.project))?.id || '',
  }));
  if (!t?.id) return;
  store.set('last-project', ui.project);
  store.set('last-agent', ui.agent);
  store.set(`mode-${ui.project}`, ui.mode);
  ui.modePicked = false;
  ui.modeOf = '';
  store.set('draft', '');
  S.tasks.set(t.id, t);
  location.hash = `#/task/${encodeURIComponent(t.id)}`;
});

const where = (p, m, agents, usable) => {
  const others = agents.filter((a) => !ready(a) && a.fix && a.name !== 'command');
  return [
      S.projects.length === 1 ? h('p', { class: 'fixed' }, h('span', { class: 'label' }, 'Project'), h('strong', null, p.name), h('span', { class: 'dim' }, ` ${p.path}`))
        : h('div', null, h('span', { class: 'label' }, 'Project'), S.projects.length > 5
          ? h('select', { class: 'input', 'aria-label': 'Project', onchange: (e) => set('project', e.target.value) }, S.projects.map((x) => h('option', { value: x.id, key: x.id, selected: x.id === ui.project }, x.name)))
          : choice('Project', S.projects.map((x) => ({ value: x.id, label: x.name, note: S.runners.length > 1 && machineOf(x)?.name })), ui.project, (v) => set('project', v))),
      h('div', null, h('span', { class: 'label' }, 'Agent'),
        usable.length ? choice('Agent', usable.map((a) => ({ value: a.name, label: a.label || agentName(a.name), note: a.name === 'demo' ? 'pretends, free' : 'ready' })), ui.agent, (v) => set('agent', v))
          : h('p', { class: 'note bad' }, `No agent is ready on ${m?.name || 'this machine'} yet. Run one of the commands below there, then come back.`),
        others.length > 0 && h('details', { class: 'fixes', open: !usable.length }, h('summary', null, `${count(others.length, 'more agent')} can be made ready`),
          others.map((a) => h('div', { key: a.name, class: 'fix' }, h('span', null, `${a.label || agentName(a.name)} ${a.installed ? 'is not signed in' : 'is not installed'}. Run this on ${m?.name || 'that machine'}:`), copyable(a.fix))))),
  ];
};

const model = () => field('Model', input('model', { placeholder: "The agent's usual one", autocomplete: 'off', spellcheck: 'false' }));
const second = (label, hint, usable, none) => field(label, h('select', { id: 'reviewer', class: 'input', onchange: (e) => { ui.reviewer = e.target.value; } },
  h('option', { value: '' }, 'Pick for me'), usable.map((a) => h('option', { value: a.name, key: a.name, selected: ui.reviewer === a.name }, a.label || agentName(a.name))), none && h('option', { value: 'none', selected: ui.reviewer === 'none' }, 'Nobody')), hint);

function huntForm() {
  const { p, m, agents } = defaults();
  const usable = agents.filter(ready);
  const chosen = agents.find((a) => a.name === ui.agent);
  ui.minutes ??= 45;
  ui.usd ??= 5;
  return h('form', { class: 'job' },
    h('div', { class: 'job-box' },
      h('label', { for: 'focus' }, 'What should they look at most? (optional)'),
      h('textarea', { id: 'focus', class: 'input prompt', rows: 3, value: ui.focus || '', placeholder: 'For example: Everything that touches money. Leave it empty to look through the whole project.', oninput: (e) => { ui.focus = e.target.value; } }),
      h('p', { class: 'hint' }, 'Five agents look through the project at once, each for another kind of bug. Another agent then tries to prove each find. You get a short list of what holds up, and a button to have each one fixed.')),
    h('div', { class: 'job-set' },
      where(p, m, agents, usable),
      h('div', null, h('span', { class: 'label' }, 'How long'), choice('How long', TIMES.map(([v, label]) => ({ value: v, label, note: v < 60 ? `up to ${v} minutes` : `up to ${v / 60} hours` })), ui.minutes, (v) => set('minutes', v))),
      h('div', null, h('span', { class: 'label' }, 'Stop when it has used'), choice('Stop when it has used', LIMITS.map(([v, label]) => ({ value: v, label })), ui.usd, (v) => set('usd', v)),
        h('p', { class: 'hint' }, 'At pay-as-you-go prices. On a plan it uses up that much of your plan. $5 is enough for a small project; a large one needs more. Agents that do not say what they cost are not counted.')),
      chosen && !chosen.sandboxed && h('div', { class: 'fix' }, h('span', null, `${m?.name || 'That machine'} cannot seal off ${agentName(chosen.name)}'s commands yet, so finds can be read and judged there, but not proven.`), chosen.sandbox_fix && [' To have them proven, run this there:', copyable(chosen.sandbox_fix)]),
      h('details', { class: 'more' }, h('summary', null, 'More choices'), model(), second('Finds checked by', 'Best is an agent of another make than the one that looks.', usable))),
    h('div', { class: 'job-go' },
      h('button', { class: 'btn main big', disabled: !!ui.starting || !usable.length, 'data-test': 'start', ...submits(hunt) }, ui.starting ? 'Starting…' : 'Start the hunt'),
      h('p', { class: 'hint' }, 'A hunt only looks. It changes nothing in your project.')));
}

const KINDS = [{ value: 'job', label: 'Change something', note: 'you say what' }, { value: 'hunt', label: 'Hunt for bugs', note: 'agents find them' }];
const kinds = () => h('div', { class: 'kinds' }, choice('What kind of task', KINDS, ui.kind || 'job', (v) => set('kind', v)));

function jobForm(big) {
  const { p, m, agents } = defaults();
  const usable = agents.filter(ready);
  const chosen = agents.find((a) => a.name === ui.agent);
  return h('form', { class: 'job', onkeydown: (e) => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) start(e); } },
    h('div', { class: 'job-box' },
      h('label', { for: 'prompt', class: big ? 'sr' : '' }, 'What should be done?'),
      h('textarea', {
        id: 'prompt', class: 'input prompt', rows: big ? 5 : 6, value: ui.prompt || '', 'data-test': 'task-prompt',
        placeholder: 'For example: The date on receipts is one day late for some people. Find out why and fix it.',
        oninput: (e) => { ui.prompt = e.target.value; store.set('draft', ui.prompt); }, ref: (el) => { if (matchMedia('(min-width: 700px)').matches) el.focus({ preventScroll: true }); },
      }),
      h('div', { class: 'ideas' }, h('span', { class: 'dim' }, 'Or start from'), IDEAS.map(([n, text]) => button(n, () => { set('prompt', text); store.set('draft', text); document.getElementById('prompt').focus(); }, { class: 'btn small' })))),
    h('div', { class: 'job-set' },
      where(p, m, agents, usable),
      h('div', null, h('span', { class: 'label' }, 'How much it asks'),
        choice('How much it asks', [
          { value: 'ask', label: 'Ask me first', note: 'before every command that does more than read' },
          { value: 'auto', label: 'Work on its own', note: chosen?.sandboxed ? 'runs ordinary commands by itself; still asks before anything risky' : 'runs the project\'s checks by itself; asks before other commands' },
        ], ui.mode, (v) => { ui.modePicked = true; set('mode', v); }),
        ui.mode === 'auto' && chosen && !chosen.sandboxed && chosen.sandbox_fix && h('div', { class: 'fix' },
          h('span', null, `${m?.name || 'That machine'} cannot fence in ${agentName(chosen.name)}'s commands yet, so it asks more often. To be asked less, run this there:`), copyable(chosen.sandbox_fix))),
      h('details', { class: 'more' }, h('summary', null, 'More choices'),
        field('Merge into', input('base', { placeholder: p?.base || 'main', autocomplete: 'off', spellcheck: 'false' }), 'The branch the finished change goes into.'),
        model(), second('Second look by', 'A second agent reads the change before you do.', usable, true))),
    h('div', { class: 'job-go' },
      h('button', { class: 'btn main big', disabled: !!ui.starting || !usable.length, 'data-test': 'start', ...submits(start) }, ui.starting ? 'Starting…' : `Start ${usable.length ? agentName(ui.agent) : 'the agent'}`),
      h('p', { class: 'hint' }, 'It works in its own copy of the project. Your files stay as they are until you approve.')));
}

const addProject = busy('adding', async () => {
  const path = (ui.path || '').trim();
  if (!path) return toast('Type the folder first.', true);
  const r = await attempt(() => api.post('/api/projects', { runner: ui.runner || S.runners[0]?.id, path }));
  if (r) { ui.path = ''; ui.added = path; toast('Looking at that folder…'); }
});

export function projectForm() {
  return h('form', { class: 'inline' },
    S.runners.length > 1 && h('select', { class: 'input', 'aria-label': 'Machine', onchange: (e) => { ui.runner = e.target.value; } }, S.runners.map((r) => h('option', { value: r.id, key: r.id }, r.name))),
    field(`Folder on ${S.runners.length > 1 ? 'that machine' : S.runners[0]?.name || 'the machine'}`, input('path', { placeholder: '/home/you/my-project', autocomplete: 'off', spellcheck: 'false', 'data-test': 'project-path' })),
    h('button', { class: 'btn main', disabled: !!ui.adding, ...submits(addProject) }, ui.adding ? 'Adding…' : 'Add project'));
}

function needs() {
  if (!can('member')) return h('p', { class: 'note' }, 'Nothing has been started yet. You can look around, and someone who can start tasks will.');
  if (!S.runners.length) return [h('p', { class: 'intro' }, 'First connect the computer that has your code. The agents run there, and your code stays there.'), connectMachine()];
  if (!S.projects.length) return [h('p', { class: 'intro' }, `${S.runners[0].name} is connected. Which folder holds your code? It has to be a git project.`), projectForm()];
  return null;
}

export function firstRun() {
  const stop = needs();
  return h('div', { class: 'first', 'data-turn': true }, h('div', { class: 'wide' },
    h('h1', { tabindex: '-1' }, stop ? 'Let’s get you to your first change' : 'What should be done first?'),
    stop || [h('p', { class: 'intro' }, 'Describe a small job in your own words. An agent does it, the project’s tests run, a second agent reads it, and then you decide.'), kinds(), ui.kind === 'hunt' ? huntForm() : jobForm(true)]));
}

export function newTask(route) {
  if (route.id === 'hunt') ui.kind ??= 'hunt';
  return page('New task', null, needs() || [kinds(), ui.kind === 'hunt' ? huntForm() : jobForm(false)]);
}
