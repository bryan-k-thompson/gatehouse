// A made-up Gatehouse that lives entirely in this page: people can start, answer, approve and merge
// with no server. It answers the same calls as the real hub. web/mock/server.mjs serves it over HTTP for tests.
import { ApiError } from './api.js';

const MIN = 60000;
const iso = (minsAgo = 0) => new Date(Date.now() - minsAgo * MIN).toISOString();
const hex = () => [...crypto.getRandomValues(new Uint8Array(20))].map((b) => b.toString(16).padStart(2, '0')).join('');

function file(path, patch, status = 'modified') {
  const l = patch.split('\n');
  return { path, old_path: '', status, added: l.filter((x) => x[0] === '+').length, removed: l.filter((x) => x[0] === '-').length, patch };
}

const CHECKS = [{ name: 'Tests', command: 'npm test' }, { name: 'Types', command: 'npm run typecheck' }, { name: 'Style', command: 'npm run lint' }];
const PASS = {
  Tests: ' Test Files  31 passed (31)\n      Tests  214 passed (214)\n   Duration  8.42s',
  Types: '> tsc --noEmit\n\nNo errors.', Style: '> eslint .\n\nNo problems found.',
};

const PROJECTS = [
  { id: 'p1', runner: 'r1', name: 'ferry-booking', path: '~/code/ferry-booking', base: 'main', merge: 'local', checks: CHECKS },
  { id: 'p2', runner: 'r2', name: 'timetable-api', path: '/srv/work/timetable-api', base: 'main', merge: 'pull_request', remote: 'example', checks: [{ name: 'Tests', command: 'go test ./...' }, { name: 'Vet', command: 'go vet ./...' }] },
  { id: 'p3', runner: 'r1', name: 'harbour-site', path: '~/code/harbour-site', base: 'main', merge: 'local', checks: [] },
];
const agents = (fenced, ...ready) => [['claude', 'Claude', 'npm install -g @anthropic-ai/claude-code'], ['codex', 'Codex', 'codex login'], ['gemini', 'Gemini', 'gemini'], ['grok', 'Grok', 'npm install -g @xai-official/grok']]
  .map(([name, label, fix]) => ({ name, label, installed: ready.includes(name) || name === 'codex' || name === 'gemini', signed_in: ready.includes(name), version: ready.includes(name) ? '2.1.0' : '', fix: ready.includes(name) ? '' : fix, sandboxed: fenced && ['claude', 'codex'].includes(name),
    sandbox_fix: !fenced && ['claude', 'codex'].includes(name) ? 'sudo apt-get install -y bubblewrap socat' : '' }));
const RUNNERS = [
  { id: 'r1', name: 'studio-mac', os: 'darwin', arch: 'arm64', version: '0.9.0', online: true, last_seen: iso(), agents: agents(true, 'claude', 'codex') },
  { id: 'r2', name: 'build-box', os: 'linux', arch: 'amd64', version: '0.9.0', online: true, last_seen: iso(), agents: agents(false, 'claude', 'gemini') },
];

const WINTER = [
  file('src/sailings/local-time.ts', `@@ -1,14 +1,17 @@
 import type { Sailing } from './types';
 
-const HARBOUR_OFFSET = 60; // minutes ahead of UTC
+const HARBOUR = 'Europe/Copenhagen';
+const clock = new Intl.DateTimeFormat('en-GB', {
+  timeZone: HARBOUR, hour: '2-digit', minute: '2-digit',
+});
 
 /** The time printed on the ticket, as the clock on the quay shows it. */
 export function departureLabel(s: Sailing): string {
-  const t = new Date(s.departsAt.getTime() + HARBOUR_OFFSET * 60_000);
-  return \`\${pad(t.getUTCHours())}:\${pad(t.getUTCMinutes())}\`;
+  return clock.format(s.departsAt);
 }
 
 export function isToday(s: Sailing, now = new Date()): boolean {
   return dayOf(s.departsAt) === dayOf(now);
 }`),
  file('src/sailings/local-time.test.ts', `@@ -0,0 +1,15 @@
+import { expect, test } from 'vitest';
+import { departureLabel } from './local-time';
+
+const at = (iso: string) => ({ departsAt: new Date(iso) }) as never;
+
+test('winter sailings use winter time', () => {
+  expect(departureLabel(at('2026-01-15T07:30:00Z'))).toBe('08:30');
+});
+
+test('summer sailings use summer time', () => {
+  expect(departureLabel(at('2026-07-15T06:30:00Z'))).toBe('08:30');
+});
+
+test('the night the clocks change', () => {
+  expect(departureLabel(at('2026-10-25T01:30:00Z'))).toBe('02:30');
+});`, 'added'),
];
const REFUND = [
  file('src/routes/refund.ts', `@@ -4,6 +4,21 @@ import { payments } from '../payments';
 
 export const routes = router();
 
+routes.post('/bookings/:number/refund', async (req, res) => {
+  const booking = await bookings.find(req.params.number);
+  if (!booking) return res.status(404).json({ error: 'No booking with that number.' });
+
+  const amount = Number(req.body.amount ?? booking.paid);
+  if (amount > booking.paid) {
+    return res.status(400).json({ error: 'That is more than was paid.' });
+  }
+
+  await payments.refund(booking.paymentId, amount);
+  await bookings.note(booking.id, \`Refunded \${amount}\`);
+  res.json({ refunded: amount });
+});
+
 routes.get('/bookings/:number', async (req, res) => {
   const booking = await bookings.find(req.params.number);
   if (!booking) return res.status(404).end();`),
  file('src/pages/booking.tsx', `@@ -38,6 +38,9 @@ export function BookingPage({ booking }: Props) {
       <Passengers list={booking.passengers} />
       <Vehicles list={booking.vehicles} />
 
+      {user.isStaff && (
+        <RefundButton number={booking.number} paid={booking.paid} />
+      )}
     </main>
   );
 }`),
];

// What the pretend agent does with a new job. The first three match the starting ideas on the New task screen.
const PLAYS = [
  {
    match: /receipt/i, look: ['Read src/receipts/render.ts', 'Read src/receipts/render.test.ts', 'Searched for toISOString'],
    say: 'Found it. The receipt takes the day from UTC, so an evening purchase west of London lands on the next day.\n\nI will use the date where the customer is, and add a test that fails on the old code.',
    ask: 'npm test -- src/receipts', edits: ['Edited src/receipts/render.ts', 'Created src/receipts/date.test.ts'],
    done: 'Receipts now show the day it was for the customer. The new test buys a ticket at 8 in the evening in Boston and expects that same day.',
    review: { summary: 'The fix is in the right place and the test fails without it.', findings: [{ file: 'src/receipts/render.ts', line: 12, severity: 'low', text: 'Old bookings have no time zone saved, so they still use the harbour’s. That is probably right, but worth knowing.' }] },
    diff: [file('src/receipts/render.ts', `@@ -8,7 +8,10 @@ export function receipt(sale: Sale): Receipt {
   return {
     number: sale.number,
     lines: sale.lines.map(line),
-    date: sale.at.toISOString().slice(0, 10),
+    date: new Intl.DateTimeFormat('en-CA', {
+      timeZone: sale.customerZone ?? HARBOUR,
+    }).format(sale.at),
     total: money(sale.total),
   };
 }`), file('src/receipts/date.test.ts', `@@ -0,0 +1,8 @@
+import { expect, test } from 'vitest';
+import { receipt } from './render';
+import { sale } from '../testing/sale';
+
+test('the receipt shows the customer’s own day', () => {
+  const s = sale({ at: '2026-03-04T01:10:00Z', customerZone: 'America/New_York' });
+  expect(receipt(s).date).toBe('2026-03-03');
+});`, 'added')],
  },
  {
    match: /no test|add a test|clear one/i, look: ['Listed src', 'Read src/fares/child.ts', 'Searched for childFare'],
    say: 'Child fares decide what families pay, and nothing tests them. I will cover the ages where the price changes.',
    ask: 'npm test -- src/fares', edits: ['Created src/fares/child.test.ts'],
    done: 'Added a test for child fares at every age where the price changes: 3, 4, 11 and 12. All pass, so the code was already right.',
    review: { summary: 'Clear and useful. It would catch a change to any of the age limits.', findings: [] },
    diff: [file('src/fares/child.test.ts', `@@ -0,0 +1,11 @@
+import { expect, test } from 'vitest';
+import { fareFor } from './child';
+
+test.each([
+  [3, 0],
+  [4, 1200],
+  [11, 1200],
+  [12, 2400],
+])('a person aged %i pays %i', (age, price) => {
+  expect(fareFor({ age, adult: 2400 })).toBe(price);
+});`, 'added')],
  },
  {
    match: /tidy|simpler|hard to follow/i, look: ['Listed src', 'Read src/vehicles/length.ts', 'Read src/vehicles/length.test.ts'],
    say: 'The code that prices a vehicle by length has four nested ifs that all do the same sum. A short table says it better.',
    ask: 'npm test -- src/vehicles', edits: ['Edited src/vehicles/length.ts'],
    done: 'Replaced the nested ifs with a table of lengths and prices. The existing tests pass without any change, so it does what it did before.',
    review: { summary: 'Same result for every length I tried by hand, and much easier to read.', findings: [] },
    diff: [file('src/vehicles/length.ts', `@@ -1,18 +1,11 @@
-export function vehiclePrice(metres: number): number {
-  if (metres > 5) {
-    if (metres > 7) {
-      if (metres > 10) {
-        return 18900;
-      }
-      return 12900;
-    }
-    return 8900;
-  }
-  return 5900;
-}
+const PRICES = [
+  { upTo: 5, price: 5900 },
+  { upTo: 7, price: 8900 },
+  { upTo: 10, price: 12900 },
+  { upTo: Infinity, price: 18900 },
+];
+
+export const vehiclePrice = (metres: number): number =>
+  PRICES.find((p) => metres <= p.upTo)!.price;`)],
  },
  {
    match: /logo|picture|photo|image/i, look: ['Read src/pages/home.tsx', 'Listed public/img'],
    say: 'The home page uses one picture for the logo. I will swap the file and correct its size on the page.',
    ask: 'npm run images', edits: ['Changed public/img/logo.png', 'Edited src/pages/home.tsx'],
    done: 'The new logo is in place. I cannot tell you whether it looks right, so please open the picture itself.',
    review: { summary: 'The page change is fine. I cannot judge the picture.', findings: [] },
    diff: [file('src/pages/home.tsx', `@@ -12,3 +12,3 @@ export function Home() {
   <header>
-    <img src="/img/logo.png" width="120" alt="Northquay Ferries" />
+    <img src="/img/logo.png" width="160" alt="Northquay Ferries" />
   </header>`), { ...file('public/img/logo.png', ''), unseen: 'This is not text.' }],
  },
  {
    match: /./, look: ['Read README.md', 'Listed src', 'Read package.json'],
    say: 'This is a sample, so I am following a script instead of really doing your job. With a real agent, this is where it explains what it found and what it plans to do.',
    ask: 'npm test', edits: ['Created notes/sample-change.md'],
    done: 'In the sample I only wrote a small note. Have a look at the change, then approve it to see how merging works.',
    review: { summary: 'A one-file note with no effect on the code.', findings: [] },
    diff: [file('notes/sample-change.md', `@@ -0,0 +1,4 @@
+# A sample change
+
+A real agent would have changed your code here.
+You would read it, see that the checks passed, and decide.`, 'added')],
  },
];

export function createSample({ many = 0, speed = 1, scene = '', talk = 0, lines = 20 } = {}) {
  const me = { id: 'u1', name: 'Robin Vale', email: 'robin@example.com' };
  const people = [{ ...me, role: 'owner', last_seen: iso() }, { id: 'u2', name: 'Priya Nair', email: 'priya@example.com', role: 'admin', last_seen: iso(4) },
    { id: 'u3', name: 'Jonas Weber', email: 'jonas@example.com', role: 'member', last_seen: iso(200) }, { id: 'u4', name: 'Mara Lind', email: 'mara@example.com', role: 'viewer', last_seen: iso(3000) }];
  const org = { id: 'o1', name: 'Northquay Ferries', other_approver: scene === 'rules', passkey_approvals: false };
  const role = scene === 'viewer' ? 'viewer' : scene === 'member' ? 'member' : 'owner';
  let out = scene === 'signedout' || scene === 'setup';
  let seq = 100;
  let n = 0;
  const tasks = new Map();
  const events = new Map();
  const entries = [];
  const listeners = new Set();
  let invites = [{ id: 'i1', email: 'sam@example.com', role: 'member', expires_at: iso(-60 * 40) }];
  let keys = [{ id: 'k1', name: 'Phone', created_at: iso(60 * 24 * 20), last_used: iso(90) }];
  const runners = scene === 'empty' ? [] : RUNNERS.map((r) => ({ ...r, ...(scene === 'offline' && r.id === 'r2' && { online: false, last_seen: iso(12) }) }));
  const projects = scene === 'empty' || scene === 'noproject' ? [] : scene === 'first' ? PROJECTS.slice(0, 1) : [...PROJECTS];

  const wait = (ms) => new Promise((r) => setTimeout(r, ms / speed));
  const user = (id = 'u1') => ({ type: 'user', id, name: people.find((p) => p.id === id)?.name });
  const agentOf = (t) => ({ type: 'agent', id: t.agent });

  // ---- State ----

  function view(t) {
    const failed = t.checks.filter((c) => !c.ok);
    const high = (t.review?.findings || []).filter((f) => f.severity === 'high');
    const own = org.other_approver && t.created_by === me.id;
    const blockers = [];
    if (t.state === 'ready') {
      for (const c of failed) blockers.push(`The check "${c.name}" failed.`);
      if (high.length) blockers.push(`${t.review.agent === 'codex' ? 'Codex' : 'The second agent'} found something serious.`);
      for (const f of t.diff.filter((x) => x.unseen)) blockers.push(`The change to ${f.path} cannot be shown to you here.`);
      if (own) blockers.push('You started this task, so someone else has to approve it.');
    }
    const notes = t.state === 'ready' && !t.checks.length ? ['This project has no checks, so nothing has tried the change out. Read it with extra care.'] : [];
    return { ...t, blockers, notes, offline: !!t.quiet_since && runners.find((r) => r.id === t.runner)?.online === false, can_approve: t.state === 'ready' && !t.approval && role !== 'viewer' && !blockers.length, can_override: t.state === 'ready' && !t.approval && role !== 'viewer' && !own && blockers.length > 0,
      starter_name: people.find((p) => p.id === t.created_by)?.name, diff: undefined, play: undefined };
  }

  function keep(t, kind, data, actor = { type: 'system', id: 'gatehouse' }, at = iso()) {
    const e = { id: String(++n).padStart(12, '0'), runner: t.runner, seq: ++seq, task: t.id, kind, at, actor, data };
    events.get(t.id).push(e);
    return e;
  }
  function emit(t, kind, data, actor, at = iso()) {
    const e = keep(t, kind, data, actor, at);
    if (kind === 'agent.text') t.last_text = data.text.split('\n')[0];
    if (kind === 'agent.tool') t.last_text = data.summary;
    t.updated_at = at;
    t.quiet_since = null;
    for (const l of listeners) l('change', { event: e, task: view(t) }, seq);
    return e;
  }
  const note = (t, text, actor, at = iso(), head = '') => entries.unshift({ id: ++n, at, actor: actor.name || 'Gatehouse', actor_id: actor.id, kind: 'x', task: t.id, title: t.title, text, head });
  function to(t, state, reason = '') { t.state = state; t.reason = reason; if (state !== 'waiting') t.asks = []; emit(t, 'task.state', { state, reason, head: t.head }); }

  function make(o) {
    const p = PROJECTS.find((x) => x.id === o.project);
    const t = { id: `t${++n}`, prompt: o.title, project_name: p.name, runner: p.runner, model: '', base: p.base, reason: '', head: '', asks: [], checks: [], review: null, approval: null,
      usage: { input_tokens: 0, output_tokens: 0, usd: 0 }, last_text: '', tries: 1, merge: null, created_by: 'u1', state: 'queued', diff: [], mode: 'ask', ...o };
    t.created_at = iso(o.mins ?? 0);
    t.updated_at = iso(o.fresh ?? o.mins ?? 0);
    tasks.set(t.id, t);
    events.set(t.id, []);
    return t;
  }
  const passed = (t, names) => (names || PROJECTS.find((p) => p.id === t.project).checks).map((c, i) => ({ name: c.name, command: c.command, head: t.head, ok: true, seconds: [8.4, 3.1, 1.9][i] || 2, tail: PASS[c.name] || 'ok' }));

  // ---- The script a task follows ----

  async function run(t, from) {
    const mine = t.turn = (t.turn || 0) + 1;
    const on = () => t.turn === mine && !['stopped', 'merged'].includes(t.state);
    const p = t.play;
    const step = async (ms, fn) => { await wait(ms); if (!on()) throw new Error('over'); fn(); };
    const tool = async (summary, ms = 1300) => {
      await step(300, () => emit(t, 'agent.tool', { name: 'tool', summary: summary.replace(/^Ran /, 'Running '), status: 'started' }, agentOf(t)));
      await step(ms, () => { emit(t, 'agent.tool', { name: 'tool', summary, status: 'ok' }, agentOf(t)); t.usage = { input_tokens: t.usage.input_tokens + 9200, output_tokens: t.usage.output_tokens + 700, usd: t.usage.usd + 0.03 }; });
    };
    try {
      if (from === 'start') {
        await step(700, () => to(t, 'working'));
        for (const s of p.look) await tool(s);
        await step(900, () => emit(t, 'agent.text', { text: p.say }, agentOf(t)));
      }
      if (from === 'note') {
        await step(1200, () => emit(t, 'agent.text', { text: 'Got it. I will change that and run everything again.' }, agentOf(t)));
      }
      for (const s of p.edits) await tool(s, 1700);
      if (from === 'start' && t.mode === 'ask') {
        const ask = { id: `a${++n}`, kind: 'permission', title: `${t.agent === 'codex' ? 'Codex' : t.agent === 'gemini' ? 'Gemini' : 'Claude'} wants to run a command`, detail: p.ask, choices: ['allow', 'allow_always', 'deny'] };
        await step(900, () => { t.asks = [ask]; t.state = 'waiting'; emit(t, 'ask.opened', ask, agentOf(t)); });
        const a = await new Promise((r) => { t.answered = r; });
        if (!on()) return;
        t.state = 'working';
        if (a.choice === 'deny') await step(1000, () => emit(t, 'agent.text', { text: 'All right, I will leave that. The project’s own checks run afterwards anyway.' }, agentOf(t)));
        else await tool(`Ran ${p.ask}`, 2200);
      }
      await step(900, () => emit(t, 'agent.text', { text: p.done }, agentOf(t)));
      t.head = hex();
      t.diff = p.diff;
      t.checks = [];
      t.review = null;
      await step(600, () => to(t, 'checking'));
      for (const c of passed(t)) await step(1500, () => { t.checks = [...t.checks, c]; emit(t, 'check.done', c); });
      if (t.reviewer !== 'none') {
        await step(500, () => to(t, 'review'));
        const by = t.reviewer || (t.agent === 'codex' ? 'claude' : 'codex');
        await step(3200, () => { t.review = { head: t.head, agent: by, complete: true, findings: [], ...p.review }; emit(t, 'review.done', t.review); });
      } else { t.review = { head: t.head, agent: 'none', complete: true, findings: [], summary: 'Reviews are turned off for this task.' }; await step(200, () => to(t, 'review')); emit(t, 'review.done', t.review); }
      await step(400, () => to(t, 'ready'));
    } catch (e) { if (e.message !== 'over') throw e; }
  }

  // ---- What is there when the page opens ----

  function seed() {
    const past = (t, list) => { for (const [mins, kind, data, actor] of list) emit(t, kind, data, actor || agentOf(t), iso(mins)); };
    const tool = (summary, status = 'ok') => ({ name: 'tool', summary, status });
    const seen = (t, fresh) => { t.updated_at = iso(fresh); };

    const receipt = make({ title: 'Let people ask for their receipt again', prompt: 'People write to us because they lost their receipt. Add a "Send it again" link on the booking page that emails the receipt to the address on the booking.', project: 'p1', agent: 'claude', state: 'waiting', mins: 9 });
    past(receipt, [[9, 'task.created', { prompt: receipt.prompt }, user()], [8.6, 'agent.tool', tool('Read src/pages/booking.tsx')], [8.4, 'agent.tool', tool('Read src/receipts/render.ts')], [8.1, 'agent.tool', tool('Searched for sendMail')],
      [7.5, 'agent.text', { text: 'There is already a receipt page, but nothing that sends email. I will add a small mailer and a link that only sends to the address **already on the booking**, so nobody can use it to email strangers.' }], [6.2, 'agent.tool', tool('Created src/mail/send.ts')], [5.1, 'agent.tool', tool('Edited src/pages/booking.tsx')]]);
    const a1 = { id: 'ask-mail', kind: 'permission', title: 'Claude wants to run a command', detail: 'npm install nodemailer@6.9.14', choices: ['allow', 'allow_always', 'deny'] };
    receipt.asks = [a1];
    past(receipt, [[4, 'ask.opened', a1]]);
    receipt.play = { ...PLAYS[0], edits: ['Edited src/mail/send.ts', 'Created src/mail/send.test.ts'], done: 'The booking page now has a "Send it again" link. It sends only to the address on the booking, and at most once a minute.', diff: [file('src/pages/booking.tsx', `@@ -31,6 +31,7 @@ export function BookingPage({ booking }: Props) {
       <h1>Booking {booking.number}</h1>
       <Sailing of={booking} />
 
+      <SendReceiptAgain number={booking.number} to={mask(booking.email)} />
       <Passengers list={booking.passengers} />
       <Vehicles list={booking.vehicles} />
 `)], review: { summary: 'Sends only to the saved address, and repeated clicks are limited.', findings: [] } };
    receipt.resume = true;

    const fares = make({ title: 'Round child fares the same way everywhere', project: 'p2', agent: 'codex', state: 'waiting', mins: 31, created_by: 'u2', prompt: 'The website and the ticket machine show child fares that differ by a cent. Make them agree.' });
    past(fares, [[31, 'task.created', { prompt: fares.prompt }, user('u2')], [29, 'agent.tool', tool('Read fares/child.go')], [28, 'agent.tool', tool('Read machine/price.go')], [26, 'agent.text', { text: 'The website rounds to the nearest cent and the ticket machine always rounds down. Either is easy. It changes what families pay, so it is not mine to pick.' }]]);
    const a2 = { id: 'ask-round', kind: 'question', title: 'Which way should child fares round?', detail: 'The website rounds to the nearest cent. The ticket machine rounds down.\nWhich one is right?', choices: ['Nearest cent', 'Always down'] };
    fares.asks = [a2];
    past(fares, [[12, 'ask.opened', a2]]);
    fares.play = { ...PLAYS[1], edits: ['Edited fares/child.go', 'Edited machine/price.go'], done: 'Both now use one shared rounding function, so they cannot drift apart again.' };
    fares.resume = true;

    if (scene === 'all') {
      const old = make({ title: 'Clear out test sailings from last year', project: 'p1', agent: 'claude', state: 'waiting', mins: 18 });
      const a3 = { id: 'ask-rm', kind: 'permission', title: 'Claude wants to delete files', detail: 'rm -rf fixtures/sailings/2024 && git push origin --delete old-fixtures', choices: ['allow', 'allow_always', 'deny'], danger: true };
      old.asks = [a3];
      past(old, [[18, 'task.created', { prompt: old.title }, user()], [3, 'ask.opened', a3]]);
      old.play = PLAYS[3];
      old.resume = true;
    }

    const winter = make({ title: 'Fix sailing times shown an hour late in winter', prompt: 'Since the clocks changed, the ticket shows 09:30 for the 08:30 sailing. It was right all summer.', project: 'p1', agent: 'claude', state: 'ready', mins: 47, head: '8c41f7e2ab90d3c5e6f7a8b9c0d1e2f3a4b5c6d7', diff: WINTER, created_by: 'u2', usage: { input_tokens: 182400, output_tokens: 6100, usd: 0.48 } });
    winter.checks = passed(winter);
    winter.review = { head: winter.head, agent: 'codex', complete: true, summary: 'The fix is right, and the tests cover both sides of the clock change.', findings: [{ file: 'src/sailings/local-time.ts', line: 4, severity: 'low', text: 'Every sailing leaves from the same harbour today. If you add one in another time zone, this has to move onto the sailing.' }] };
    past(winter, [[47, 'task.created', { prompt: winter.prompt }, user('u2')], [46, 'agent.tool', tool('Read src/sailings/local-time.ts')], [45.6, 'agent.tool', tool('Read src/tickets/print.ts')], [45.2, 'agent.tool', tool('Searched for HARBOUR_OFFSET')],
      [44, 'agent.text', { text: 'The harbour’s clock is written down as "always 60 minutes ahead", and `print.ts` adds one more hour that was meant for summer only. When the clocks changed, nobody took it off again.\n\nI will use the real time zone instead, which knows when the clocks change.' }],
      [42, 'agent.tool', tool('Edited src/sailings/local-time.ts')], [41, 'agent.tool', tool('Created src/sailings/local-time.test.ts')], [40, 'ask.opened', { id: 'x', kind: 'permission', title: '', detail: 'npm test -- src/sailings', choices: [] }], [39, 'ask.answered', { ask: 'x', choice: 'allow' }, user('u2')], [38.4, 'agent.tool', tool('Ran npm test -- src/sailings')],
      [38, 'agent.text', { text: 'Done. Tickets now show the time on the quay all year. I added three tests:\n\n- a winter sailing\n- a summer sailing\n- the night the clocks change' }],
      ...winter.checks.map((c, i) => [37 - i * 0.2, 'check.done', c, { type: 'system', id: 'gatehouse' }]), [34, 'review.done', winter.review], [33.9, 'task.state', { state: 'ready' }, { type: 'system', id: 'gatehouse' }]]);
    winter.play = { ...PLAYS[0], edits: ['Edited src/sailings/local-time.ts'], diff: WINTER, done: 'Changed as you asked. Everything still passes.', review: winter.review };

    const refund = make({ title: 'Let staff refund a booking from its page', prompt: 'Add a refund button for staff on the booking page. Part refunds too.', project: 'p1', agent: 'claude', state: 'ready', mins: 95, fresh: 22, head: '2f9ad04c71be0a6655d4c3b2a190f8e7d6c5b4a3', diff: REFUND, tries: 2, created_by: 'u3', usage: { input_tokens: 240100, output_tokens: 9300, usd: 0.71 } });
    refund.checks = passed(refund);
    refund.review = { head: refund.head, agent: 'codex', complete: true, summary: 'The page hides the button, but the server does not check who is asking.', findings: [{ file: 'src/routes/refund.ts', line: 7, severity: 'high', text: 'Anyone who knows a booking number can refund it. The button is only shown to staff, but this address answers everybody. Check `user.isStaff` here too.' }, { file: 'src/routes/refund.ts', line: 11, severity: 'medium', text: 'A negative amount gets through and would charge the customer.' }] };
    past(refund, [[95, 'task.created', { prompt: refund.prompt }, user('u3')], [90, 'agent.tool', tool('Read src/routes/refund.ts')], [80, 'agent.tool', tool('Edited src/routes/refund.ts')], [78, 'agent.tool', tool('Edited src/pages/booking.tsx')], [70, 'agent.text', { text: 'Staff now see a refund button. It suggests the full amount and lets them lower it.' }], ...refund.checks.map((c, i) => [60 - i, 'check.done', c, { type: 'system', id: 'gatehouse' }]), [22, 'review.done', refund.review], [22, 'task.state', { state: 'ready', reason: 'Sent back once already for the same finding. A person needs to decide.' }, { type: 'system', id: 'gatehouse' }]]);
    refund.play = { ...PLAYS[0], edits: ['Edited src/routes/refund.ts', 'Created src/routes/refund.test.ts'], diff: [file('src/routes/refund.ts', REFUND[0].patch.replace("+  const booking = await bookings.find(req.params.number);\n", "+  if (!req.user?.isStaff) return res.status(403).json({ error: 'Only staff can refund.' });\n+  const booking = await bookings.find(req.params.number);\n").replace('amount > booking.paid)', 'amount <= 0 || amount > booking.paid)')), REFUND[1]], done: 'The server now checks that the person is staff, and refuses amounts of zero or less. Both have tests.', review: { summary: 'Both problems are fixed and tested.', findings: [] } };

    const map = make({ title: 'Move the harbour map to the new map library', project: 'p3', agent: 'gemini', state: 'failed', mins: 160, fresh: 71, reason: 'Gemini has used up today’s allowance for this account. Try again tomorrow, or start the same job with another agent.' });
    past(map, [[160, 'task.created', { prompt: map.title }, user()], [150, 'agent.tool', tool('Read src/map/index.ts')], [140, 'agent.tool', tool('Ran npm ls leaflet')], [71, 'task.state', { state: 'failed', reason: map.reason }, { type: 'system', id: 'gatehouse' }]]);
    map.play = PLAYS[3];

    const live = make({ title: 'Warn before the last ferry of the day', prompt: 'If someone books an evening trip with no way back that day, tell them before they pay.', project: 'p1', agent: 'claude', state: 'working', mins: 2 });
    past(live, [[2, 'task.created', { prompt: live.prompt }, user()], [1.6, 'agent.tool', tool('Read src/checkout/steps.tsx')]]);
    live.last_text = 'Read src/checkout/steps.tsx';
    live.play = { look: ['Read src/sailings/schedule.ts', 'Searched for returnSailing', 'Read src/checkout/summary.tsx', 'Read src/copy/en.json'], say: 'The timetable already knows the last sailing of each day. I will compare it with the trip and show one clear sentence above the Pay button.', edits: ['Created src/checkout/last-ferry.ts', 'Edited src/checkout/summary.tsx', 'Edited src/copy/en.json'], ask: 'npm run test:browser -- checkout',
      done: 'People now see "This is the last ferry today. There is no way back until 06:40 tomorrow." before they pay.', review: { summary: 'Works, and stays quiet when a return is booked.', findings: [] },
      diff: [file('src/checkout/last-ferry.ts', `@@ -0,0 +1,9 @@
+import { schedule } from '../sailings/schedule';
+import type { Trip } from './types';
+
+/** The first way back when the trip leaves someone overnight, or null. */
+export function strandedUntil(trip: Trip): Date | null {
+  if (trip.back) return null;
+  const later = schedule.from(trip.arrivesAt, trip.to);
+  return later.sameDay ? null : later.departsAt;
+}`, 'added'), file('src/checkout/summary.tsx', `@@ -22,6 +22,8 @@ export function Summary({ trip }: Props) {
       <Lines of={trip} />
       <Total of={trip} />
 
+      {until && <Notice>{t('lastFerry', { until })}</Notice>}
+
       <PayButton trip={trip} />
     </section>`)] };

    const quick = (title, project, agent, state, mins, more = {}) => { const t = make({ title, project, agent, state, mins, play: PLAYS[3], ...more }); past(t, [[mins, 'task.created', { prompt: t.prompt }, user(t.created_by)]]); seen(t, more.fresh ?? mins); return t; };
    quick('Show the weather for each crossing', 'p3', 'claude', 'working', 14, { fresh: 0, created_by: 'u3', last_text: 'Reading how the crossing page gets its data' });
    quick('Speed up the timetable search', 'p2', 'gemini', 'working', 22, { fresh: 1, last_text: 'Ran go test -bench=Search. The slow part is loading every sailing first', created_by: 'u2' });
    const c = quick('Stop double bookings when two people pay at once', 'p2', 'claude', 'checking', 38, { fresh: 0, head: hex() });
    c.checks = passed(c).slice(0, 1);
    quick('Explain why a card was refused', 'p1', 'codex', 'review', 51, { fresh: 2, head: hex() }).checks = passed(c);
    quick('Add Danish and German to the ticket machine', 'p2', 'codex', 'queued', 1, { created_by: 'u3', reason: 'Starts when another task finishes on build-box' });
    if (scene === 'all') quick('Work out why the nightly import takes an hour', 'p2', 'claude', 'working', 64, { fresh: 14, last_text: 'Running the import with timing turned on' }).quiet_since = iso(14);
    if (scene === 'offline') for (const t of tasks.values()) if (t.runner === 'r2' && ['working', 'checking', 'review'].includes(t.state)) t.quiet_since = iso(12);
    if (scene === 'all') { const m = quick('Hide sold-out sailings by default', 'p2', 'claude', 'merging', 60, { fresh: 0, reason: "Waiting for the pull request's own checks: https://example.com/pull/41", head: hex(), approval: { user: 'Robin Vale', user_id: 'u1', at: iso(), head: '' } }); m.approval.head = m.head; m.checks = passed(m); m.review = { head: m.head, agent: 'codex', complete: true, summary: 'Small and safe.', findings: [] }; }

    for (const [title, project, agent, mins, by] of [['Print tickets with larger seat numbers', 'p1', 'claude', 130, 'u1'], ['Remember the last harbour people picked', 'p1', 'codex', 210, 'u2'], ['Remove the old payment provider', 'p2', 'claude', 1500, 'u1'], ['Fix the broken link in the winter newsletter', 'p3', 'claude', 1740, 'u3'], ['Say how long the crossing takes', 'p3', 'gemini', 3100, 'u2']]) {
      const t = quick(title, project, agent, 'merged', mins + 40, { fresh: mins, head: hex(), created_by: by, diff: PLAYS[2].diff });
      t.checks = passed(t);
      t.review = { head: t.head, agent: agent === 'codex' ? 'claude' : 'codex', complete: true, summary: 'Nothing wrong that I can see.', findings: [] };
      const who = by === 'u1' ? 'u2' : 'u1';
      t.approval = { user: user(who).name, user_id: who, at: iso(mins), head: t.head };
      t.merge = { head: t.head, commit: hex(), base: 'main' };
      past(t, [[mins + 30, 'agent.tool', tool('Edited src/index.ts')], [mins + 28, 'agent.text', { text: 'Done, with a test.' }], [mins + 5, 'review.done', t.review], [mins, 'gate.approved', { head: t.head, method: 'session' }, user(who)], [mins, 'gate.merged', t.merge, { type: 'system', id: 'gatehouse' }]]);
      note(t, 'approved this exact version', user(who), iso(mins), t.head);
    }
    quick('Try a dark ticket design', 'p1', 'claude', 'stopped', 2900, { fresh: 2800, reason: 'Stopped by Priya Nair' });

    seedHunt(past);

    const e = (t, text, actor, mins, head) => entries.push({ id: ++n, at: iso(mins), actor: actor.name, actor_id: actor.id, kind: 'x', task: t.id, title: t.title, text, head });
    e(winter, 'said yes to: npm test -- src/sailings', user('u2'), 39);
    e(refund, 'sent it back: Part refunds too', user('u3'), 85);
    e(live, 'started', user(), 2);
    e(receipt, 'started', user(), 9);
    entries.sort((a, b) => (a.at < b.at ? 1 : -1));

    const verbs = ['Check', 'Rename', 'Simplify', 'Test', 'Document', 'Speed up'];
    const things = ['the fare table', 'the boarding list', 'the seat picker', 'the sign-in page', 'the harbour feed', 'the refund email', 'the crew list'];
    const states = ['working', 'working', 'working', 'checking', 'review', 'merged'];
    for (let i = 0; i < many; i++) quick(`${verbs[i % 6]} ${things[i % 7]} (${i + 1})`, ['p1', 'p2', 'p3'][i % 3], ['claude', 'codex', 'gemini'][i % 3], states[i % 6], 5 + i, { fresh: i / 4, head: hex(), last_text: 'Reading the code that decides what to show' });
    if (many) {
      const all = [...tasks.values()].filter((t) => t.state === 'working');
      setInterval(() => { const t = all[Math.floor(Math.random() * all.length)]; emit(t, 'agent.tool', tool(`Read src/file-${Math.floor(Math.random() * 900)}.ts`), agentOf(t)); }, 25);
    }
    return live;
  }

  // ---- A bug hunt ----

  const AREAS = [['results', 'Wrong results'], ['data', 'Lost or doubled data'], ['input', 'Input nobody expected'], ['access', 'Who may see and do what'], ['promises', 'Broken promises']];
  const BUGS = [
    { area: 'results', title: 'Splitting a fare between three people loses a cent', file: 'src/fares/split.ts', line: 14, severity: 'high', state: 'proven', text: 'A fare of $100.00 split three ways becomes $33.33 three times. The last cent is never charged to anybody, so each such booking is short.',
      why: 'I split 100.00 by three and added the parts up again: 99.99. The booking page does this for every group trip.',
      evidence: { command: 'node gatehouse-proof/B1/split.test.mjs', shows: 'BUG: three parts of 100.00 add up to 99.99', tail: 'BUG: three parts of 100.00 add up to 99.99', files: [{ path: 'gatehouse-proof/B1/split.test.mjs', text: "import { split } from '../../src/fares/split.ts';\n\nconst sum = split(10000, 3).reduce((a, b) => a + b, 0);\nif (sum !== 10000) {\n  console.log(`BUG: three parts of 100.00 add up to ${(sum / 100).toFixed(2)}`);\n  process.exit(1);\n}" }] } },
    { area: 'data', title: 'Pressing Pay twice books the same seats twice', file: 'src/checkout/pay.ts', line: 41, severity: 'high', state: 'proven', text: 'Two requests that arrive together both see the seats as free, and both book them. People on a slow connection press twice.',
      why: 'I sent two requests at once, twenty times. Eleven times there were two bookings for the same seats.',
      evidence: { command: 'node gatehouse-proof/B2/twice.test.mjs', shows: 'BUG: 2 bookings for seat 14A', tail: 'try 1: 1 booking\ntry 2: 2 bookings\nBUG: 2 bookings for seat 14A', files: [{ path: 'gatehouse-proof/B2/twice.test.mjs', text: "import { pay } from '../../src/checkout/pay.ts';\n// ... sends two at once and counts the bookings" }] } },
    { area: 'input', title: 'A name with an apostrophe breaks the boarding list', file: 'src/boarding/export.ts', line: 88, severity: 'medium', state: 'likely', text: "With O'Neill in the list, the export stops at that name and everybody after it is missing.", why: 'The code puts the name between single quotes as it is. I found no test in this project that I could run against the export without the real printer.\n\nNot proven: the checker found it to be true, but wrote no test for it.' },
    { area: 'access', title: 'Anybody can read another customer’s booking', file: 'src/bookings/get.ts', line: 9, severity: 'high', state: 'aside', text: 'The number of the booking is all it asks for.', why: 'Not true. The router checks the session before this is reached, in src/server/auth.ts line 30.' },
    { area: 'promises', title: 'The help says trips can be moved for free', file: 'src/copy/en.json', line: 212, severity: 'low', state: 'aside', text: 'There is a fee of $5.', why: 'Meant to be so. The text is shown only for flexible tickets, which have no fee.' },
  ].map((b, i) => ({ id: `B${i + 1}`, checker: b.state && 'codex', ...b }));
  const slim = ({ id, title, file, line, severity, area, state }) => ({ id, title, file, line, severity, area, state });
  const putIn = (list, x) => (list.some((y) => y.id === x.id) ? list.map((y) => (y.id === x.id ? x : y)) : [...list, x]);
  const bugsOf = (id) => { let out = []; for (const e of events.get(id)) if (e.kind === 'hunt.bug') out = putIn(out, e.data); return out; };
  const area = ([id, name], state, finds = 0, note = '') => ({ id, name, state, rounds: state === 'done' ? 1 : 0, finds, note });
  const findsIn = (id) => BUGS.filter((b) => b.area === id).length;

  function seedHunt(past) {
    const t = make({ title: 'Bug hunt in tickets-web', project: 'p1', agent: 'claude', state: 'found', mins: 330, fresh: 296, mode: 'hunt', prompt: 'Bug hunt in tickets-web', reason: '2 bugs proven, and 1 more likely.', usage: { input_tokens: 2400000, output_tokens: 61000, usd: 3.12 },
      hunt: { minutes: 45, usd: 5, areas: AREAS.map((a) => area(a, 'done', findsIn(a[0]))), bugs: BUGS.map(slim) } });
    t.project_name && (t.title = `Bug hunt in ${t.project_name}`);
    past(t, [[330, 'task.created', { prompt: t.title }, user()], ...AREAS.map((a, i) => [322 - i, 'hunt.area', area(a, 'done', findsIn(a[0])), { type: 'system', id: 'gatehouse' }]),
      ...BUGS.map((b, i) => [310 - i, 'hunt.bug', b, { type: 'agent', id: 'codex' }]), [296, 'task.state', { state: 'found', reason: t.reason }, { type: 'system', id: 'gatehouse' }]]);
  }

  async function runHunt(t) {
    const mine = t.turn = (t.turn || 0) + 1;
    const step = async (ms, fn) => { await wait(ms); if (t.turn !== mine || t.state === 'stopped') throw new Error('over'); fn(); };
    const news = (kind, x) => { const k = kind === 'hunt.area' ? 'areas' : 'bugs'; t.hunt = { ...t.hunt, [k]: putIn(t.hunt[k], k === 'bugs' ? slim(x) : x) }; emit(t, kind, x, agentOf(t)); };
    try {
      await step(600, () => to(t, 'working'));
      for (const a of AREAS) await step(80, () => news('hunt.area', area(a, 'looking')));
      for (const b of BUGS) {
        await step(900, () => emit(t, 'agent.tool', { name: 'read', summary: `Read ${b.file}`, status: 'ok' }, agentOf(t)));
        await step(900, () => news('hunt.bug', { ...b, state: 'new', why: '', checker: '', evidence: undefined }));
        await step(200, () => { t.usage = { input_tokens: t.usage.input_tokens + 400000, output_tokens: t.usage.output_tokens + 9000, usd: t.usage.usd + 0.5 }; news('hunt.area', area(AREAS.find((a) => a[0] === b.area), 'done', findsIn(b.area))); });
      }
      for (const b of BUGS) await step(1100, () => news('hunt.bug', b));
      await step(700, () => to(t, 'found', '2 bugs proven, and 1 more likely.'));
    } catch (e) { if (e.message !== 'over') throw e; }
  }

  // One job that printed far more than a page can hold, as a hub keeps it: the start, the newest part, and a note between.
  function seedLong() {
    const t = make({ title: 'Move every page to the new date library', project: 'p2', agent: 'claude', state: 'working', mins: 600, fresh: 0, prompt: 'Replace the old date library on every page. Run everything after each page, so we know which one breaks.', play: PLAYS[3] });
    keep(t, 'task.created', { prompt: t.prompt }, user(), iso(600));
    const output = (i, long) => Array.from({ length: long }, (_, l) => `page ${i}, line ${l + 1}: 09:30 became 09:30, and 21:15 became 21:15`).join('\n');
    const total = 3100;
    for (let i = 1; i <= total; i++) {
      const at = iso(599 - (i * 590) / total);
      if (i === 700) keep(t, 'agent.cut', { bytes: 118000000, pieces: 1843 }, undefined, at);
      if (i % 50 === 0) { keep(t, 'ask.opened', { id: `long-${i}`, kind: 'permission', title: '', detail: `npm test -- page-${i}`, choices: [] }, agentOf(t), at); keep(t, 'ask.answered', { ask: `long-${i}`, choice: 'allow' }, user('u2'), at); }
      keep(t, 'agent.tool', { name: 'tool', summary: `Edited src/pages/page-${i}.tsx`, status: 'ok' }, agentOf(t), at);
      keep(t, 'agent.text', { text: i % 400 === 0 ? output(i, 1000) : `Page ${i} is done.\n\n${output(i, 20)}` }, agentOf(t), at);
      if (i === 100) note(t, 'said yes to: npm test -- page-100', user('u2'), at);
    }
    t.last_text = `Page ${total} is done.`;
    if (talk) { let i = total; setInterval(() => emit(t, 'agent.text', { text: `Page ${++i} is done.\n\n${output(i, lines)}` }, agentOf(t)), talk).unref?.(); }
  }

  let live;
  if (!['first', 'empty', 'noproject'].includes(scene)) live = seed();
  if (scene === 'long') seedLong();
  let started = false;

  // ---- The calls ----

  const need = (id) => { const t = tasks.get(id); if (!t) throw new ApiError('That task is not here any more.', 'not_found', 404); return t; };
  const past = [
    { id: 'h1', source: 'an earlier tool', type: 'conversation', title: 'Why do some bookings have no email address?', at: iso(60 * 24 * 40), snippet: 'Bookings made at the ticket machine never ask for one, so about 8% have none.', body: { agent: 'claude', messages: [{ who: 'person', text: 'Why do some bookings have no email address?' }, { who: 'agent', text: 'Bookings made at the ticket machine never ask for one. About 8% of last year’s bookings came from there.' }, { who: 'person', text: 'Can we send those people a text message instead?' }, { who: 'agent', text: 'Only if they gave a phone number, which the machine does ask for. I found 1,204 with a number and no email.' }] } },
    { id: 'h2', source: 'an earlier tool', type: 'task', title: 'Split the checkout into three steps', at: iso(60 * 24 * 52), snippet: 'Trip, people, payment. Each step saves by itself.', body: { agent: 'claude', messages: [{ who: 'person', text: 'Split the checkout into three steps.' }, { who: 'agent', text: 'Done: trip, people, payment. Each step saves by itself, so going back loses nothing.' }] } },
    { id: 'h3', source: 'an earlier tool', type: 'conversation', title: 'Which pages load slowest on a phone?', at: iso(60 * 24 * 61), snippet: 'The timetable, because it loads every sailing of the year.', body: { agent: 'claude', messages: [{ who: 'person', text: 'Which pages load slowest on a phone?' }, { who: 'agent', text: 'The timetable, because it loads every sailing of the year before showing today.' }] } },
  ];

  // A page of a task's events, as the hub cuts them: about 1.5 MB, at most 1000, oldest first.
  function pageOf(all, q) {
    const after = q.has('after');
    const at = Number(q.get('after') || q.get('before')) || (after ? 0 : Infinity);
    const some = after ? all.filter((e) => e.seq > at) : all.filter((e) => e.seq < at).reverse();
    let room = 1.5e6;
    const over = some.findIndex((e, i) => i > 0 && (i === 1000 || (room -= 200 + (some[i - 1].data?.text?.length || 0)) <= 0));
    const list = over < 0 ? some : some.slice(0, over);
    if (!after) list.reverse();
    return { events: list, first: list[0]?.seq || 0, last: list.at(-1)?.seq || (after ? at : 0), more: over >= 0, later: after ? over >= 0 : at <= (all.at(-1)?.seq || 0) };
  }

  const calls = [
    ['GET', /^\/api\/me$/, () => {
      if (out) throw new ApiError('Sign in to carry on.', 'signed_out', 401, { mode: 'team', signup: scene === 'setup' ? 'setup' : 'open' });
      return { user: me, org, orgs: [{ id: 'o1', name: org.name, role }], role, mode: scene === 'local' || scene === 'first' ? 'local' : 'team', plan: 'team', features: { push: true, passkeys: true, payments: true } };
    }],
    ['POST', /^\/api\/(login|signup)$/, (b) => {
      if (b.password === 'wrong password') throw new ApiError('That email and password do not match.', 'bad_login', 401);
      out = false;
      return {};
    }],
    ['POST', /^\/api\/logout$/, () => { out = true; return {}; }],
    ['GET', /^\/api\/state$/, () => {
      if (live && !started) { started = true; wait(2500).then(() => run(live, 'start')); }
      return { tasks: [...tasks.values()].map(view), projects, runners, seq };
    }],
    ['POST', /^\/api\/tasks$/, (b) => {
      if (!b.prompt?.trim() && !b.title) throw new ApiError('Say what should be done first.', 'empty', 400);
      const t = make({ ...b, base: b.base || 'main', runner: PROJECTS.find((p) => p.id === b.project)?.runner });
      if (b.hunt) {
        t.hunt = { ...b.hunt, areas: AREAS.map((a) => area(a, 'waiting')), bugs: [] };
        emit(t, 'task.created', { ...b }, user());
        note(t, 'started', user());
        runHunt(t);
        return view(t);
      }
      t.play = PLAYS.find((p) => p.match.test(b.prompt));
      emit(t, 'task.created', { ...b }, user());
      note(t, 'started', user());
      run(t, 'start');
      return view(t);
    }],
    ['GET', /^\/api\/tasks\/([^/]+)$/, (b, id, q) => ({ task: view(need(id)), ...pageOf(events.get(id), q) })],
    ['GET', /^\/api\/tasks\/([^/]+)\/bugs$/, (b, id) => { need(id); return { bugs: bugsOf(id) }; }],
    ['POST', /^\/api\/tasks\/([^/]+)\/fix$/, (b, id) => {
      const from = need(id);
      const taken = [...tasks.values()].filter((t) => t.from?.hunt === id && t.state !== 'stopped').map((t) => t.from.bug);
      if (b.bugs.some((x) => taken.includes(x))) throw new ApiError('Somebody already started a fix for that bug. Stop that one first to start another.', 'wrong_state', 409);
      return { tasks: b.bugs.map((x) => {
        const bug = bugsOf(id).find((y) => y.id === x);
        const t = make({ title: `Fix: ${bug.title}`, prompt: `Repair this bug: ${bug.title}\n\nWhere: ${bug.file}, line ${bug.line}\n\nWhat happens:\n${bug.text}`, project: from.project, agent: from.agent, mode: b.mode, from: { hunt: id, bug: x } });
        t.play = PLAYS.at(-1);
        emit(t, 'task.created', { prompt: t.prompt }, user());
        run(t, 'start');
        return view(t);
      }) };
    }],
    ['GET', /^\/api\/tasks\/([^/]+)\/diff$/, (b, id) => {
      const t = need(id);
      if (runners.find((r) => r.id === t.runner)?.online === false) throw new ApiError('The machine with this code is out of touch, so the change cannot be shown right now.', 'offline_runner', 503);
      return { head: t.head, base: t.base, files: t.diff, truncated: false };
    }],
    ['POST', /^\/api\/tasks\/([^/]+)\/(message|stop|retry|sendback)$/, (b, id, what) => {
      const t = need(id);
      if (what === 'stop') { t.answered?.({}); t.asks = []; note(t, 'stopped', user()); to(t, 'stopped', `Stopped by ${me.name}`); t.turn++; return { ok: true, online: true }; }
      if (t.hunt) { note(t, 'tried again', user()); to(t, 'queued'); runHunt(t); return { ok: true, online: true }; }
      if (b.text) emit(t, 'user.message', { text: b.text }, user());
      if (what === 'message') wait(1500).then(() => t.state === 'working' && emit(t, 'agent.text', { text: 'Thanks, I will take that into account.' }, agentOf(t)));
      else {
        note(t, what === 'retry' ? 'tried again' : `sent it back: ${b.text}`, user());
        Object.assign(t, { approval: null, checks: [], review: null, tries: t.tries + 1 });
        to(t, 'working');
        run(t, what === 'retry' ? 'start' : 'note');
      }
      return { ok: true, online: true };
    }],
    ['POST', /^\/api\/tasks\/([^/]+)\/approve$/, (b, id) => {
      const t = need(id);
      const v = view(t);
      if (b.head !== t.head) throw new ApiError('The code changed after you opened it.', 'head_moved', 409);
      if (!v.can_approve && !(v.can_override && b.override)) throw new ApiError(v.blockers[0] || 'This cannot be approved yet.', 'blocked', 409);
      t.approval = { user: me.name, user_id: me.id, at: iso(), head: t.head, override: b.override };
      emit(t, 'gate.approved', { head: t.head, method: 'session', override: b.override }, user());
      note(t, b.override ? `approved this exact version with a reason: ${b.override}` : 'approved this exact version', user(), iso(), t.head);
      (async () => {
        await wait(700); to(t, 'merging');
        await wait(1600);
        t.merge = { head: t.head, commit: hex(), base: t.base };
        t.state = 'merged';
        emit(t, 'gate.merged', t.merge);
        note(t, 'merged', { type: 'system', id: 'gatehouse' }, iso(), t.merge.commit);
      })();
      return { ok: true, online: true };
    }],
    ['POST', /^\/api\/asks\/([^/]+)$/, (b, id) => {
      const t = [...tasks.values()].find((x) => x.asks.some((a) => a.id === id));
      if (!t) throw new ApiError('Someone already answered that.', 'answered', 409);
      const ask = t.asks.find((a) => a.id === id);
      t.asks = [];
      t.state = 'working';
      t.last_text = 'Carrying on with your answer';
      emit(t, 'ask.answered', { ask: id, ...b }, user());
      note(t, ask.kind === 'permission' ? `said ${b.choice === 'deny' ? 'no' : 'yes'} to: ${ask.detail}` : `answered "${b.choice || b.text}" to: ${ask.title}`, user());
      if (t.resume) { t.resume = false; run(t, 'answer'); } else t.answered?.(b);
      return { ok: true, online: true };
    }],
    ['GET', /^\/api\/projects$/, () => ({ projects })],
    ['POST', /^\/api\/projects$/, (b) => {
      const p = { ...PROJECTS[0], id: `p${++n}`, runner: b.runner, path: b.path, name: b.path.split(/[\\/]/).filter(Boolean).pop() || b.path };
      if (!PROJECTS.includes(p)) PROJECTS.push(p);
      projects.push(p);
      wait(500).then(() => { for (const l of listeners) l('change', { event: { kind: 'runner.changed' }, task: null }, 0); });
      return { ok: true, online: true };
    }],
    ['POST', /^\/api\/runners\/code$/, () => {
      if (!runners.length) wait(6000).then(() => { runners.push(RUNNERS[0]); for (const l of listeners) l('change', { event: { kind: 'runner.changed' }, task: null }, 0); });
      return { code: 'QUAY-7K2M-VN4X', url: 'https://gatehouse.example.com', expires_at: iso(-10) };
    }],
    ['DELETE', /^\/api\/runners\/(.+)$/, () => ({ ok: true })],
    ['GET', /^\/api\/members$/, () => ({ members: people.map((p) => ({ ...p, can_reset: scene !== 'viewer' && p.id !== me.id && p.role !== 'owner' && p.id !== 'u3' })), invites })],
    ['POST', /^\/api\/members\/(.+)\/reset$/, () => ({ link: 'https://gatehouse.example.com/reset?token=sample-only', expires_at: iso(-60) })],
    ['POST', /^\/api\/me\/password$/, (b) => { if (b.old === 'wrong password') throw new ApiError('That is not the password you have now.', 'bad_password', 403); return { ok: true, passkeys: 1 }; }],
    ['GET', /^\/api\/reset\/(.+)$/, (b, id) => { if (id === 'old') throw new ApiError('This link was used or has run out. Ask for a new one.', 'bad_reset', 410); return { email: me.email, name: me.name, passkeys: 1 }; }],
    ['POST', /^\/api\/reset$/, () => { out = false; return { ok: true, passkeys: 1 }; }],
    ['PATCH', /^\/api\/members\/(.+)$/, (b, id) => { people.find((p) => p.id === id).role = b.role; return { ok: true }; }],
    ['DELETE', /^\/api\/members\/(.+)$/, (b, id) => { people.splice(people.findIndex((p) => p.id === id), 1); return { ok: true, machines: [] }; }],
    ['POST', /^\/api\/invites$/, (b) => { invites = [...invites, { id: `i${++n}`, ...b, expires_at: iso(-60 * 24 * 7) }]; return { link: 'https://gatehouse.example.com/invite?token=sample-only' }; }],
    ['POST', /^\/api\/invites\/accept$/, () => { out = false; return {}; }],
    ['GET', /^\/api\/invites\/(.+)$/, (b, id) => { if (id === 'old') throw new ApiError('This invitation has run out.', 'expired', 404); return { org_name: org.name, email: 'sam@example.com', role: 'member', has_account: false }; }],
    ['DELETE', /^\/api\/invites\/(.+)$/, (b, id) => { invites = invites.filter((i) => i.id !== id); return { ok: true }; }],
    ['GET', /^\/api\/org$/, () => ({ ...org, usage: { bytes: 212e6, bytes_max: 5e9, tasks: tasks.size, notices: scene === 'all' ? ['You have used 90% of your space for imported history.'] : [] } })],
    ['POST', /^\/api\/org\/tidy$/, () => ({ ok: true, freed: 0 })],
    ['PATCH', /^\/api\/org$/, (b) => Object.assign(org, b)],
    ['GET', /^\/api\/record$/, (b, q) => { const s = (q.get('q') || '').toLowerCase(); return { entries: entries.filter((e) => !s || `${e.title} ${e.text} ${e.actor}`.toLowerCase().includes(s)), next: null, intact: true }; }],
    ['GET', /^\/api\/record\.csv$/, () => new Blob([['when', 'who', 'what', 'task', 'version'].join(','), ...entries.map((e) => [e.at, e.actor, e.text, e.title, e.head].map((x) => `"${String(x || '').replace(/^[=+\-@]/, "'$&").replace(/"/g, '""')}"`).join(','))].map((l) => l + '\n'), { type: 'text/csv' })],
    ['GET', /^\/api\/billing$/, () => ({ enabled: true, plan: 'team', state: 'active', seats: 3, seats_used: 3, price_usd: 20, period_ends: iso(-60 * 24 * 19), can_pay: false, can_manage: true, can_add_member: true, can_start: true })],
    ['POST', /^\/api\/billing\/(checkout|portal)$/, () => { throw new ApiError('This is a sample, so there is nothing to pay.', 'sample', 400); }],
    ['GET', /^\/api\/history$/, (b, q) => { const s = (q.get('q') || '').toLowerCase(); const items = past.filter((h) => JSON.stringify(h).toLowerCase().includes(s)); return { items, total: items.length, next: null }; }],
    ['GET', /^\/api\/history\/(.+)$/, (b, id) => past.find((h) => h.id === id)],
    ['GET', /^\/api\/passkeys$/, () => ({ passkeys: keys })],
    ['DELETE', /^\/api\/passkeys\/(.+)$/, (b, id) => { keys = keys.filter((k) => k.id !== id); return { ok: true }; }],
    ['POST', /^\/api\/passkeys\//, () => { throw new ApiError('Passkeys do not work in the sample.', 'sample', 400); }],
  ];

  return {
    async request(method, path, body) {
      await wait(60);
      const url = new URL(path, 'http://sample');
      for (const [m, re, fn] of calls) {
        const hit = m === method && url.pathname.match(re);
        if (!hit) continue;
        const data = fn(body || {}, ...hit.slice(1).map(decodeURIComponent), url.searchParams);
        return data instanceof Blob ? data : structuredClone(JSON.parse(JSON.stringify(data)));
      }
      throw new ApiError('The sample does not do that.', 'sample', 404);
    },
    stream(after, focus, on) {
      const l = (type, data, s) => on.message(type, data && JSON.parse(JSON.stringify(data)), s);
      listeners.add(l);
      queueMicrotask(on.open);
      const ping = setInterval(() => on.message('ping', {}, 0), 20000);
      return () => { listeners.delete(l); clearInterval(ping); };
    },
  };
}
