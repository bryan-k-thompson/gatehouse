// The gate: what stands between a change and the main branch, and the one button that opens it.
import * as api from './api.js';
import { h, redraw } from './dom.js';
import { S, attempt, away, can, isMe, ownRule, pressed, project, catchUp, runner, toast, waitFor } from './store.js';
import { button, set, submits, ui } from './parts.js';
import { inline } from './text.js';
import { unseenIn } from './diff.js';
import { agentName, brief, count, seconds, short, since } from './words.js';

// ---- The three conditions. Each is: pass | fail | turn | busy | todo ----

// The gate treats a severity it does not know as serious, so the page does too.
export const serious = (f) => f.severity !== 'medium' && f.severity !== 'low';

// With the second look turned off the hub sends an empty review by "none". Nobody read anything, so nothing here says so.
export const unread = (t) => !t.review || t.review.agent === 'none';

// "off" is a condition that does not apply. It is never shown as passed.
export function conditions(t) {
  const s = t.state;
  const over = s === 'merged' || s === 'merging';
  const failed = t.checks.filter((c) => !c.ok);
  const high = (t.review?.findings || []).filter(serious);
  const checks = failed.length ? 'fail' : s === 'checking' ? 'busy' : t.checks.length ? 'pass' : over || s === 'review' || s === 'ready' ? 'off' : 'todo';
  const review = high.length ? 'fail' : s === 'review' ? 'busy' : !unread(t) ? (t.review.complete ? 'pass' : 'fail') : over || s === 'ready' ? 'off' : 'todo';
  const you = over || t.approval || pressed(t) ? 'pass' : s === 'ready' && !failed.length && !high.length && !ownRule(t) ? 'turn' : 'todo';
  return { checks, review, you, failed, high };
}

// The arm is the barrier. On the board it is five short lengths, from writing to merged.
export function arm(t) {
  const c = conditions(t);
  const s = t.state;
  const write = s === 'waiting' || s === 'failed' ? 'turn' : s === 'working' ? 'busy' : s === 'queued' || s === 'stopped' ? 'todo' : 'pass';
  const parts = [write, c.checks, c.review, c.you, s === 'merged' ? 'pass' : s === 'merging' ? 'busy' : 'todo'];
  return h('span', { class: 'arm', 'aria-hidden': 'true' }, parts.map((p) => h('i', { class: p })));
}

export function barrier(c, open, label) {
  const part = (state, x) => h('g', { class: `len ${state}` }, h('rect', { class: 'base', x, y: 47, width: 82, height: 14 }),
    h('path', { class: 'stripes', d: [0, 1, 2].map((i) => `M${x + 6 + i * 27} 61l9-14h13l-9 14z`).join('') }));
  return h('div', { class: 'barrier', 'data-open': !!open },
    h('svg', { viewBox: '0 0 300 100', role: 'img', 'aria-label': label },
      h('g', { class: 'swing' },
        h('rect', { class: 'weight', x: 14, y: 50, width: 30, height: 8 }), h('rect', { class: 'weight', x: 0, y: 43, width: 16, height: 22, rx: 2 }),
        part(c.checks, 40), part(c.review, 124), part(c.you, 208),
        h('path', { class: 'tip', d: 'M292 47h1a7 7 0 0 1 0 14h-1z' })),
      h('path', { class: 'post', d: 'M25 44a7 7 0 0 1 14 0v56H25z' }), h('path', { class: 'post', d: 'M19 94h26v6H19z' }),
      h('circle', { class: 'pin', cx: 32, cy: 54, r: 3.5 })));
}

// ---- A question from an agent ----

const LABEL = { allow: 'Allow once', allow_always: 'Allow every time in this task', deny: "Don't allow" };

// The machine ends a question it had to shorten with notes in square brackets. At the end of a long box nobody would
// see them, so they are taken out and said beside the buttons.
const NOTE = /\n\[([^\n\]]*too long to show[^\n\]]*)\]$/;
function readAsk(ask) {
  let text = ask.detail || '';
  const notes = [];
  for (let m; (m = NOTE.exec(text)); text = text.slice(0, m.index)) notes.unshift(m[1]);
  const cut = notes.filter((n) => !n.includes('choices'));
  const lines = text.split('\n').length;
  return { text, cut: cut.join(' '), listless: notes.filter((n) => !cut.includes(n)).join(' '), long: lines > 9 || text.length > 400, lines };
}

export function askSlip(t, ask, head = 'h2') {
  const k = `ask-${ask.id}`;
  const who = agentName(t.agent);
  const permission = ask.kind === 'permission';
  const { text, cut, listless, long, lines } = readAsk(ask);
  const answer = async (choice, words) => {
    if (ui[`${k}-busy`]) return;
    set(`${k}-busy`, choice || 'text');
    const r = await attempt(() => api.post(`/api/asks/${encodeURIComponent(ask.id)}`, { choice, ...(words && { text: words }) }));
    ui[`${k}-busy`] = '';
    if (r && permission) ui[`asked-${t.id}`] = (ui[`asked-${t.id}`] || 0) + 1;
    if (r) ui[`${k}-sent`] = choice || 'text';
    redraw();
  };
  const sent = ui[`${k}-sent`];
  const working = ui[`${k}-busy`];
  const sure = ui[`${k}-sure`];
  const press = (c) => () => {
    if (ask.danger && c === 'allow' && !sure) return set(`${k}-sure`, true);
    answer(c);
  };
  // "Always" is not offered for something that can do harm: that decision is made each time.
  const ORDER = ask.danger ? ['deny', 'allow'] : ['allow', 'deny', 'allow_always'];
  const main = ask.danger ? 'deny' : 'allow';
  // Only where the machine can fence the agent in does the other way really ask less.
  const tired = permission && !ask.danger && t.mode === 'ask' && ui[`asked-${t.id}`] >= 2 && (runner(t.runner)?.agents || []).some((a) => a.name === t.agent && a.sandboxed);
  const choices = (ask.choices || []).filter((c) => !(ask.danger && c === 'allow_always')).sort((a, b) => ORDER.indexOf(a) - ORDER.indexOf(b));

  return h('section', { class: 'slip', key: k, 'aria-label': `${who} asks: ${brief(text)}`, 'data-ask': ask.id },
    h(head, null, ask.title || (permission ? `${who} wants to do something` : `${who} has a question`)),
    permission ? h('pre', { class: 'command', tabindex: '0', 'aria-label': 'The exact command' }, h('code', null, text)) : h('p', long ? { class: 'question long', tabindex: '0', role: 'group', 'aria-label': 'The whole question' } : { class: 'question' }, text),
    ask.says && h('p', { class: 'hint', 'data-test': 'says' }, `${who} says it is for: ${ask.says}`),
    long && !cut && h('p', { class: 'hint' }, `This is long${lines > 9 ? `: ${lines.toLocaleString()} lines` : ''}. Scroll in the box to read all of it.`),
    cut && h('div', { class: 'unseen-note', 'data-test': 'cut' }, h('p', null, h('strong', null, 'You are not seeing all of this.')), h('p', null, cut)),
    listless && h('p', { class: 'note' }, listless),
    ask.danger && h('p', { class: 'danger' }, "Look closely. This can delete things, spend money, or reach outside the agent's own copy."),
    sent ? h('p', { class: 'note', role: 'status' }, sent === 'deny' ? `Told ${who} no.` : `Sent. ${who} carries on.`)
      : !can('member') ? h('p', { class: 'note' }, 'Someone who can approve has to answer this.')
        : [
          h('div', { class: `answers ${choices.length > 8 ? 'many' : ''}` }, choices.map((c, i) => button(
            working === c ? 'Sending…' : sure && c === 'allow' ? (cut ? 'Yes, without seeing all of it' : /^(Change|Read|Open|Use) /.test(ask.title) ? 'Yes, allow it' : 'Yes, run it') : LABEL[c] || c,
            press(c),
            { class: `btn ${permission ? (c === main ? 'main' : c === 'allow_always' ? 'quiet' : sure ? 'bad' : '') : ''}`, disabled: !!working, 'data-choice': i + 1, 'data-test': c === 'allow' ? 'ask-allow' : `ask-${c}` }))),
          !permission && h('form', { class: 'reply' },
            h('input', { class: 'input', 'aria-label': choices.length ? 'Or answer in your own words' : 'Your answer', placeholder: choices.length ? 'Or answer in your own words' : 'Your answer', value: ui[`${k}-text`] || '', oninput: (e) => { ui[`${k}-text`] = e.target.value; } }),
            h('button', { class: 'btn main', disabled: !!working, ...submits(() => { const v = (ui[`${k}-text`] || '').trim(); if (v) answer('', v); }) }, 'Send')),
          tired && h('p', { class: 'hint', 'data-test': 'tired' }, 'Asked too often? Start the next job with “Work on its own”. Anything risky still waits for you.'),
        ]);
}

// The whole case for approving, in one line.
export function evidence(t) {
  const n = t.review?.findings?.length;
  return `${t.checks.length ? `${count(t.checks.length, 'check')} passed.` : 'No checks to run.'} ${!unread(t) ? `${agentName(t.review.agent)} read it and ${n ? `left ${count(n, 'note')}` : 'found nothing wrong'}.` : 'No second look was asked for.'}`;
}

// ---- A task that has gone silent ----

export function silentSlip(t, head = 'h2') {
  const who = agentName(t.agent);
  const id = encodeURIComponent(t.id);
  const wait = button("I'll wait", () => waitFor(t), { class: 'btn' });
  if (t.offline) {
    const m = runner(t.runner)?.name || 'The machine';
    return h('section', { class: 'slip' }, h(head, null, `${m} has been out of touch for ${since(t.quiet_since)}`),
      h('p', null, `If it is asleep or switched off, wake it and start Gatehouse there. ${who} carries on by itself. Nothing is lost.`), h('div', { class: 'answers' }, wait));
  }
  return h('section', { class: 'slip' }, h(head, null, `${who} has said nothing for ${since(t.quiet_since)}`),
    h('p', null, 'It may be busy with something long, or stuck. You can wait, ask it, or stop it. Its work so far is kept.'),
    h('div', { class: 'answers' },
      button('Ask how it is going', async () => { if (await attempt(() => api.post(`/api/tasks/${id}/message`, { text: 'How is it going? Say in a line or two what you are doing now, and whether you are stuck.' }))) waitFor(t); }, { class: 'btn main' }),
      wait, button('Stop it', () => attempt(() => api.post(`/api/tasks/${id}/stop`)), { class: 'btn quiet' })));
}

// ---- Approving ----

// What pressing Approve really does, for this project.
export function outcome(t) {
  const p = project(t.project);
  const base = t.base || p?.base || 'the main branch';
  const words = t.checks.length ? `Approve and merge into ${base}` : 'Approve without checks and merge';
  const name = t.project_name || p?.name || 'the project';
  if (p?.merge === 'pull_request') return { button: words, detail: `Sends ${short(t.head)} of ${name} to its online home, opens a pull request into ${base}, waits for the checks there, and merges it.` };
  const where = runner(t.runner)?.name;
  return { button: words, detail: `Adds ${short(t.head)} to ${base} in ${name}${where ? ` on ${where}` : ''}, and nowhere else. Sending it on to others is up to you.` };
}

const machineName = (t) => runner(t.runner)?.name || 'the machine';

async function approve(t, override) {
  const k = `approve-${t.id}`;
  if (ui[k]) return;
  set(k, true);
  try {
    const body = { head: t.head, ...(override && { override }) };
    if (S.me.org?.passkey_approvals) {
      const { publicKey } = await api.post('/api/passkeys/approve/begin', { task: t.id, ...body });
      body.passkey = await api.usePasskey(publicKey);
    }
    const r = await api.post(`/api/tasks/${encodeURIComponent(t.id)}/approve`, body);
    const now = S.tasks.get(t.id);
    if (now?.state === 'ready') S.tasks.set(t.id, { ...now, can_approve: false, can_override: false }); // until the hub says more
    if (r.online === false) toast(`Approved. ${runner(t.runner)?.name || 'The machine'} is out of touch, so it merges when it is back.`);
  } catch (e) {
    if (e.code === 'head_moved') {
      toast('The code changed after you opened it, so nothing was approved. Read the new version first.', true);
      if (S.open?.id === t.id) catchUp();
    } else toast(e.message, true);
  }
  ui[k] = false;
  redraw();
}

// What the agent needs to hear when its work is held up, so nobody has to type it.
function whatToFix(t) {
  const c = conditions(t);
  return ['Please fix what is holding this up:', ...c.failed.map((x) => `- The check "${x.name}" (${x.command}) ${x.not_run ? `could not run: ${x.not_run}` : 'failed.'}`), ...c.high.map((f) => `- ${f.file ? `${f.file}${f.line ? ` line ${f.line}` : ''}: ` : ''}${f.text}`)].join('\n');
}

// Files in this change that nobody can read here. Said right where the button is.
function blind(t) {
  const files = S.open?.id === t.id && S.open.diff?.head === t.head ? unseenIn(S.open.diff) : [];
  if (!files.length) return null;
  return h('div', { class: 'unseen-note', 'data-test': 'unseen' },
    h('p', null, h('strong', null, `You have not seen ${files.length === 1 ? 'one changed file' : count(files.length, 'changed file')}.`), ` ${files.length === 1 ? 'It' : 'They'} cannot be shown here:`),
    h('ul', null, files.slice(0, 5).map((f) => h('li', { key: f.path }, h('code', null, f.path))), files.length > 5 && h('li', null, `and ${files.length - 5} more`)));
}

export function approveBox(t) {
  const k = `approve-${t.id}`;
  const { button: label, detail } = outcome(t);
  const pending = ui[k] || pressed(t);
  const text = ui[k] ? 'Approving…' : pending ? (away(t) ? `Approved, waiting for ${machineName(t)}` : 'Approved, merging…') : label;
  const notes = (t.notes || []).map((n) => h('p', { class: 'aside', key: n }, inline(n)));
  if (!can('member')) return h('p', { class: 'note' }, 'You can look at this, but someone else has to approve it.');

  if (t.can_approve || pending) {
    return h('div', { class: 'approve' }, blind(t),
      button(text, () => approve(t), { class: 'btn main big', disabled: pending, 'data-test': 'approve', 'aria-describedby': 'approve-detail' }),
      h('p', { class: 'hint', id: 'approve-detail' }, detail, S.me.org?.passkey_approvals && ' Your passkey is asked for.'), notes);
  }
  const why = h('div', { class: 'blocked', id: 'approve-why' }, blind(t),
    h('p', null, h('strong', null, 'You cannot approve this yet:')),
    h('ul', null, (t.blockers?.length ? t.blockers : ['It is not finished.']).map((b) => h('li', null, inline(b)))), notes);
  const off = button(label, null, { class: 'btn main big', disabled: true, 'data-test': 'approve', 'aria-describedby': 'approve-why' });
  if (!t.can_override) return h('div', { class: 'approve' }, off, why);
  const fix = conditions(t);
  const back = (fix.failed.length > 0 || fix.high.length > 0) && button(ui[`${k}-back`] ? 'Sending back…' : `Send it back to ${agentName(t.agent)} to fix`, async () => {
    set(`${k}-back`, true);
    await attempt(() => api.post(`/api/tasks/${encodeURIComponent(t.id)}/sendback`, { text: whatToFix(t) }));
    set(`${k}-back`, false);
  }, { class: 'btn main dark', disabled: !!ui[`${k}-back`], 'data-test': 'send-back' });
  const again = (fix.failed.length > 0 || t.review?.complete === false) && button('Run the checks and second look again', () => attempt(() => api.post(`/api/tasks/${encodeURIComponent(t.id)}/retry`)), { class: 'btn' });
  if (!ui[`${k}-anyway`]) return h('div', { class: 'approve' }, off, why, back, again, button('Approve anyway, with a reason', () => set(`${k}-anyway`, true), { class: 'btn quiet', 'data-test': 'approve-anyway' }));
  const reason = (ui[`${k}-reason`] || '').trim();
  return h('div', { class: 'approve' }, why,
    h('label', { for: 'why' }, 'Why is it safe to merge anyway?'),
    h('textarea', { id: 'why', class: 'input', rows: 3, value: ui[`${k}-reason`] || '', oninput: (e) => { ui[`${k}-reason`] = e.target.value; redraw(); }, 'data-test': 'reason' }),
    h('p', { class: 'hint' }, 'Your name and this reason go in the record for good.'),
    button(pending ? text : `${label} anyway`, () => approve(t, reason), { class: 'btn bad big', disabled: pending || reason.length < 5, 'data-test': 'approve-override' }));
}

// ---- The panel beside a task ----

const TICK = { pass: 'Passed', fail: 'Failed', busy: 'Now', turn: 'Your turn', todo: 'Not yet' };

function condition(state, word, title, line, ...kids) {
  return h('li', { class: `cond ${state}` },
    h('div', { class: 'cond-head' }, h('strong', null, title), h('span', { class: `tag ${state}` }, word || TICK[state])),
    line && h('p', null, line), kids);
}

// A merge can wait a long time: for a pull request's own checks, or for a machine that is away.
function stopMerge(t) {
  const waiting = (t.state === 'merging' && (t.reason || away(t))) || (pressed(t) && away(t));
  if (!waiting || !can('member')) return null;
  const k = `unmerge-${t.id}`;
  return h('div', { class: 'unmerge' },
    button(ui[k] ? 'Stopping…' : 'Stop, do not merge', async () => {
      set(k, true);
      const r = await attempt(() => api.post(`/api/tasks/${encodeURIComponent(t.id)}/stop`));
      if (r?.online === false) toast(t.state === 'ready' ? `The approval is taken back. The task stops when ${machineName(t)} is back.` : `${machineName(t)} is out of touch. It stops when it is back, unless it has already merged.`);
      set(k, false);
    }, { class: 'btn', disabled: !!ui[k], 'data-test': 'stop-merge' }),
    h('p', { class: 'hint' }, 'This takes the approval back. The work is kept, and you can try again later.'));
}

export function gatePanel(t, goToFinding) {
  const c = conditions(t);
  const open = t.state === 'merged';
  const base = t.merge?.base || t.base || project(t.project)?.base || 'main';
  const head = open ? `Merged into ${base}`
    : t.state === 'merging' ? `Merging into ${base}`
      : c.failed.length || c.high.length ? (t.state === 'ready' ? 'Held at the gate' : `Back with ${agentName(t.agent)} to fix`)
        : t.state === 'ready' ? (t.can_approve ? 'Only your approval is missing' : pressed(t) ? (away(t) ? `Approved, waiting for ${machineName(t)}` : `Merging into ${base}`) : ownRule(t) ? 'Waiting for someone else' : 'Held at the gate') : 'Not at the gate yet';

  return h('section', { class: 'gate', 'data-turn': t.state === 'ready' && !pressed(t), 'aria-labelledby': 'gate-title' },
    barrier(c, open, open ? 'The barrier is up' : 'The barrier is down'),
    h('h2', { id: 'gate-title' }, head),
    t.state === 'ready' && !(S.phone && (t.can_approve || pressed(t))) && approveBox(t), // on a phone the button sits at the thumb instead
    /^(Ready|Merged into \S+\.$)/.test(t.reason || 'Ready') || !['ready', 'merging', 'merged'].includes(t.state) ? null : h('p', { class: 'why' }, inline(t.reason)),
    stopMerge(t),
    h('ol', { class: 'conds' },
      condition(c.checks, c.checks === 'off' ? 'None' : c.failed.length && c.failed.every((x) => x.not_run) ? 'Could not run' : '', 'Checks', c.checks === 'busy' ? `Running: ${count(t.checks.length, 'check')} done so far.`
        : t.checks.length ? null : c.checks === 'off' ? 'This project has no checks.' : 'The project’s own tests run when the agent is done.',
      t.checks.map((x) => h('details', { key: x.name, class: 'check', open: !x.ok },
        h('summary', null, h('span', { class: x.ok ? 'dot pass' : 'dot fail', role: 'img', 'aria-label': x.ok ? 'Passed' : x.not_run ? 'Could not run' : 'Failed' }), h('span', { class: 'check-name' }, x.name), h('span', { class: 'dim' }, seconds(x.seconds))),
        x.not_run && h('p', null, `It could not run on this machine. ${x.not_run}`),
        h('p', { class: 'dim' }, x.not_run ? 'Meant to run ' : 'Ran ', h('code', null, x.command), ' on ', h('code', null, short(x.head))),
        x.tail && h('pre', { tabindex: '0' }, h('code', null, x.tail))))),
      condition(c.review, c.high.length ? 'Found a problem' : c.review === 'fail' ? 'Not finished' : c.review === 'off' ? 'Turned off' : '', 'Second look', c.review === 'busy' ? 'Another agent is reading the change.'
        : !unread(t) ? `${agentName(t.review.agent)}: ${t.review.summary || (t.review.complete ? 'finished reading.' : 'could not finish reading.')}`
          : c.review === 'off' ? 'No other agent has read this change.' : 'Another agent reads the change before you do.',
      (t.review?.findings || []).map((f, i) => h('div', { class: `finding ${serious(f) ? 'high' : ''}`, key: i },
        h('p', null, h('span', { class: 'sev' }, { medium: 'Worth a look', low: 'Small' }[f.severity] || 'Serious'), ' ', inline(f.text)),
        f.file && h('button', { type: 'button', class: 'link', onclick: () => goToFinding(f) }, f.line ? `${f.file}, line ${f.line}` : f.file)))),
      condition(c.you, c.you === 'pass' ? 'Approved' : '', c.you === 'pass' ? 'A person' : ownRule(t) ? 'Someone else' : 'You', t.approval ? `${isMe(t.approval.user_id) ? 'You' : t.approval.user} approved ${short(t.approval.head)}${t.approval.override ? `, with a reason: ${t.approval.override}` : ''}.`
        : pressed(t) ? 'This version is approved.' : ownRule(t) ? 'Your team asks for a second person.' : t.state === 'ready' ? null : 'Nothing merges until a person says so.')),
    open && t.merge && h('p', { class: 'hint' }, `Commit ${short(t.merge.commit)}. `, t.merge.url && h('a', { href: t.merge.url, target: '_blank', rel: 'noopener noreferrer' }, 'See the pull request')));
}
