// Checks the page in a real browser at four widths, in the built-in sample and against the mock hub.
// Run: node --test web/test/*.test.mjs   (needs Playwright; set PLAYWRIGHT_FROM to a node_modules folder if it is not found)
import test from 'node:test';
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { createRequire } from 'node:module';
import { execFileSync } from 'node:child_process';
import { readdir, readFile } from 'node:fs/promises';
import { runInNewContext } from 'node:vm';
import { serve } from '../mock/server.mjs';

function load() {
  for (const from of [process.env.PLAYWRIGHT_FROM, import.meta.dirname, execFileSync('npm', ['root', '-g']).toString().trim()]) {
    try { if (from) return createRequire(from + '/x.js')('playwright'); } catch { /* try the next place */ }
  }
  throw new Error('Playwright is not installed.');
}
const { chromium } = load();
const WIDTHS = [360, 390, 768, 1440];
const PHONE = { width: 360, height: 740 };
let browser;

async function open(url, { width = 1440, height = 900, ...more } = {}) {
  browser ??= await chromium.launch();
  const context = await browser.newContext({ viewport: { width, height }, isMobile: width < 700, hasTouch: width < 700, ...more });
  const page = await context.newPage();
  page.problems = [];
  page.on('pageerror', (e) => page.problems.push(e.message));
  page.on('console', (m) => { if (m.type() === 'error' && !/401|403|409|410/.test(m.text())) page.problems.push(m.text()); });
  await page.goto(url);
  await page.waitForSelector('h1');
  return page;
}
const done = async (page) => { assert.deepEqual(page.problems, []); await page.unrouteAll({ behavior: 'ignoreErrors' }); await page.context().close(); };
// Each test closes its own browser: a file-level after() waits for everything to be closed first, so it would never run.
const hub = async (t, options) => {
  const h = await serve(options);
  t.after(async () => { h.close(); await browser?.close(); browser = null; });
  return h;
};
const named = (page, text) => page.locator('a', { hasText: text }).first();

for (const width of WIDTHS) {
  test(`every screen fits at ${width}`, async (t) => {
    const { url } = await hub(t, { scene: 'all' });
    const page = await open(url, { width });
    for (const at of ['', 'new', 'projects', 'people', 'record', 'plan', 'history', 'history/h1', 'you', 'invite/abc']) {
      await page.goto(`${url}/#/${at}`);
      await page.waitForTimeout(250);
      const wide = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
      assert.ok(wide <= 0, `/${at} is ${wide} px too wide`);
      assert.equal(await page.locator('h1').count(), 1, `/${at} has one main heading`);
    }
    await done(page);
  });

  test(`start, answer, approve and merge at ${width}, with no server`, async (t) => {
    const { url } = await hub(t);
    const page = await open(`${url}/?sample=1&speed=12`, { width });
    await page.locator(width < 900 ? '.tabs-bottom a:has-text("New task")' : '[data-test=new-task]').click();
    await page.getByRole('button', { name: 'Fix a bug' }).click();
    await page.click('[data-test=start]');
    await page.click('[data-test=ask-allow]');
    await page.click('[data-test=approve]:not(:disabled)');
    await page.waitForSelector('.task[data-state=merged]');
    assert.match(await page.locator('#gate-title').innerText(), /Merged into main/);
    await done(page);
  });
}

test('a phone answers a question in one tap from the board, and approves in two', async (t) => {
  const { url } = await hub(t);
  const page = await open(`${url}/?sample=1&speed=5`, { width: 360, height: 740 });
  await page.locator('.card', { hasText: 'receipt again' }).locator('[data-test=ask-allow]').tap();
  await page.waitForFunction(() => ![...document.querySelectorAll('.card')].some((c) => c.textContent.includes('receipt again')));
  await page.getByRole('link', { name: 'Read it and approve' }).tap();
  const button = page.locator('[data-test=approve]');
  await button.waitFor();
  assert.equal(await button.count(), 1);
  const box = await button.boundingBox();
  assert.ok(box.y + box.height <= 740 && box.height >= 44, 'the button is in reach without scrolling');
  await button.tap();
  await page.waitForSelector('.task[data-state=merged]');
  await done(page);
});

test('something dangerous takes a second, deliberate press', async (t) => {
  const { url } = await hub(t, { scene: 'all' });
  const page = await open(url);
  const card = page.locator('.card', { hasText: 'Clear out test sailings' });
  assert.match(await card.locator('.btn.main').innerText(), /Don't allow/);
  assert.equal(await card.locator('[data-test=ask-allow_always]').count(), 0);
  await card.locator('[data-test=ask-allow]').click();
  await card.getByRole('button', { name: 'Yes, run it' }).click();
  await card.waitFor({ state: 'detached' });
  await done(page);
});

test('a held change says why, can be sent back, and needs a reason to override', async (t) => {
  const { url } = await hub(t, { speed: 5 });
  const page = await open(url);
  await named(page, 'refund a booking').click();
  assert.ok(await page.locator('[data-test=approve]').isDisabled());
  assert.match(await page.locator('.blocked').innerText(), /found something serious/);
  await page.click('[data-test=approve-anyway]');
  const go = page.locator('[data-test=approve-override]');
  assert.ok(await go.isDisabled());
  await page.fill('[data-test=reason]', 'Only staff can reach this address today.');
  await go.click();
  await page.waitForSelector('.task[data-state=merged]');
  await page.goto(`${url}/#/record`);
  await page.waitForSelector('.entry');
  assert.match(await page.locator('.record').innerText(), /Only staff can reach this address today/);
  await done(page);
});

test('a silent task asks for a look, and stops asking when told to wait', async (t) => {
  const { url } = await hub(t, { scene: 'all' });
  const page = await open(url);
  const card = page.locator('.card', { hasText: 'nightly import' });
  assert.match(await card.innerText(), /has said nothing for 14 minutes/);
  await card.getByRole('button', { name: "I'll wait" }).click();
  await card.waitFor({ state: 'detached' });
  assert.equal(await page.locator('.row', { hasText: 'nightly import' }).count(), 1);
  await done(page);
});

test('a project with no checks says so on the button', async (t) => {
  const { url } = await hub(t, { speed: 20 });
  const page = await open(`${url}/#/new`);
  await page.locator('.pick', { hasText: 'harbour-site' }).click();
  await page.locator('.pick', { hasText: 'Work on its own' }).click();
  await page.fill('#prompt', 'Tidy up the footer');
  await page.click('[data-test=start]');
  const go = page.locator('[data-test=approve]:not(:disabled)');
  assert.equal(await go.innerText(), 'Approve without checks and merge');
  assert.match(await page.locator('.aside').innerText(), /no checks/);
  await go.click();
  await page.waitForSelector('.task[data-state=merged]');
  await done(page);
});

test('working on its own says honestly how much it still asks', async (t) => {
  const { url } = await hub(t);
  const page = await open(`${url}/#/new`);
  const own = page.locator('.pick', { hasText: 'Work on its own' });
  await page.locator('.pick', { hasText: 'ferry-booking' }).click();
  await own.click();
  await own.getByText('runs ordinary commands by itself').waitFor();
  assert.equal(await page.getByText('bubblewrap').count(), 0);
  await page.locator('.pick', { hasText: 'timetable-api' }).click();
  await own.getByText('asks before other commands').waitFor();
  await page.getByText('bubblewrap').waitFor();
  await page.locator('.pick', { hasText: 'Gemini' }).click();
  await page.getByText('bubblewrap').waitFor({ state: 'detached' });
  await done(page);
});

test('what was not checked or read is never called passed', async (t) => {
  const { url } = await hub(t, { speed: 20 });
  const page = await open(`${url}/#/new`);
  await page.locator('.pick', { hasText: 'harbour-site' }).click();
  await page.locator('.pick', { hasText: 'Work on its own' }).click();
  await page.locator('.more summary').click();
  await page.selectOption('#reviewer', 'none');
  await page.fill('#prompt', 'Tidy up the footer');
  await page.click('[data-test=start]');
  await page.locator('[data-test=approve]:not(:disabled)').waitFor();
  assert.deepEqual(await page.locator('.cond .tag').allInnerTexts(), ['None', 'Turned off', 'Your turn']);
  await page.locator('#tab-story').click();
  await page.getByText('no other agent read this').waitFor();
  const story = await page.locator('.task').innerText();
  assert.doesNotMatch(story, /none read|nothing wrong|agent is reading/i);
  assert.doesNotMatch(story, /Running \d/);
  await done(page);
});

test('text from agents and people never becomes markup', async (t) => {
  const { url } = await hub(t);
  const page = await open(`${url}/?sample=1&speed=20`);
  const nasty = '<img src=x onerror="window.owned=1"><b>hi</b> [a](javascript:alert(1)) javascript:alert(1)';
  await page.goto(`${url}/?sample=1&speed=20#/new`);
  await page.fill('#prompt', nasty);
  await page.click('[data-test=start]');
  await page.waitForSelector('.said');
  assert.match(await page.locator('.said').first().innerText(), /<img src=x/);
  assert.equal(await page.evaluate(() => window.owned), undefined);
  assert.equal(await page.locator('main img, main b, a[href^="javascript"]').count(), 0);
  const kept = await page.evaluate(async () => { const { safeUrl } = await import('./js/dom.js'); return ['javascript:alert(1)', ' javascript:x', '//evil.example', 'data:text/html,x', 'https://ok.example/', '#/task/1'].map(safeUrl); });
  assert.deepEqual(kept, [null, null, null, null, 'https://ok.example/', '#/task/1']);
  await done(page);
});

test('a lost connection is said out loud, and the page catches up', async (t) => {
  const h = await hub(t, { speed: 3 });
  const page = await open(h.url);
  const port = Number(new URL(h.url).port);
  h.close();
  await page.waitForSelector('.lost');
  await page.goto(`${h.url}/#/new`);
  await page.fill('#prompt', 'Keep these words');
  await page.click('[data-test=start]');
  await page.waitForSelector('.toast.bad');
  assert.equal(await page.inputValue('#prompt'), 'Keep these words');
  const again = await serve({ port });
  t.after(again.close);
  await page.waitForSelector('.lost', { state: 'detached', timeout: 15000 });
  page.problems = page.problems.filter((p) => !/ERR_CONNECTION|ERR_EMPTY|ERR_INCOMPLETE|Failed to fetch/.test(p));
  await done(page);
});

test('opens with no connection once it has been visited', async (t) => {
  const sw = await readFile(new URL('../app/sw.js', import.meta.url), 'utf8');
  for (const f of await readdir(new URL('../app/js/', import.meta.url))) assert.ok(f === 'sample.js' || sw.includes(`'js/${f}'`), `sw.js keeps js/${f}`);
  const h = await hub(t);
  const page = await open(h.url);
  await page.evaluate(() => navigator.serviceWorker.ready);
  h.close();
  await page.reload();
  await page.waitForSelector('text=Trying again');
  await page.context().close();
});

// Headless browsers refuse notifications, so the service worker runs here with a stand-in for the browser.
test('a notification shows the question, and a tap opens its task', async () => {
  const on = {};
  const shown = [];
  let opened;
  const self = {
    addEventListener: (type, fn) => { on[type] = fn; },
    registration: { scope: 'https://g.example/', showNotification: async (title, o) => shown.push({ title, ...o }) },
    clients: { matchAll: async () => [], openWindow: async (u) => { opened = String(u); } },
  };
  runInNewContext(await readFile(new URL('../app/sw.js', import.meta.url), 'utf8'), { self, URL, location: { origin: 'https://g.example' }, encodeURIComponent });
  const fire = async (type, e) => { let work; on[type]({ ...e, waitUntil: (p) => { work = p; } }); await work; };
  await fire('push', { data: { json: () => ({ title: 'Claude wants to run a command', body: 'npm test', task: 't 1', tag: 'x', org: 'o1' }) } });
  await fire('push', { data: null });
  assert.deepEqual(shown.map((n) => [n.title, n.body, n.data.open]), [['Claude wants to run a command', 'npm test', '#/task/t%201/o1'], ['An agent needs you', 'Open Gatehouse to see what it is.', '#/']]);
  await fire('notificationclick', { notification: { close() {}, data: shown[0].data } });
  assert.equal(opened, 'https://g.example/#/task/t%201/o1');
});

// ---- A job whose agent printed a lot: about 5.7 MB in 7 pages, and more that the hub left out ----

const LONG = 'Move every page to the new date library';
async function openLong(t, options = {}, size = PHONE) {
  const h = await hub(t, { scene: 'long', ...options });
  const page = await open(h.url, size);
  const id = await page.evaluate((title) => [...document.querySelectorAll('a')].find((a) => a.textContent.includes(title)).hash.split('/')[2], LONG);
  const read = (query = '') => fetch(`${h.url}/api/tasks/${id}${query}`, { headers: { 'X-Gatehouse': '1' } }).then((r) => r.json());
  page.reads = [];
  page.on('request', (r) => { if (r.url().includes(`/api/tasks/${id}`)) page.reads.push(new URL(r.url()).search); });
  const go = async (at = '') => { await page.goto(`${h.url}/#/task/${id}${at}`); await page.waitForSelector('.chapter'); };
  return { h, page, id, read, go };
}
const drawn = (page) => page.evaluate(() => ({ ids: [...document.querySelectorAll('.chapter')].map((c) => c.dataset.id), elements: document.querySelectorAll('*').length }));
const topOf = (page, id) => page.evaluate((x) => document.querySelector(`.chapter[data-id="${x}"]`)?.getBoundingClientRect().top, id);
const more = (page, name) => page.getByRole('button', { name, exact: true }).first();

test('a very long job opens at its newest part, from one page of it', async (t) => {
  const { page, go } = await openLong(t);
  const from = Date.now();
  await go();
  t.diagnostic(`first part after ${Date.now() - from} ms`);
  assert.deepEqual(page.reads, ['']);
  assert.match(await page.locator('.chapter').last().innerText(), /^Page 3100 is done/);
  assert.ok((await drawn(page)).elements < 600);
  await more(page, 'Go to the newest').tap();
  await page.waitForFunction(() => scrollY > 500);
  assert.ok(await page.locator('.pulse').evaluate((el) => { const r = el.getBoundingClientRect(); return r.top > 0 && r.bottom < innerHeight; }), 'the end of the story is in view');
  await done(page);
});

test('showing earlier parts keeps the reading place, misses nothing, and keeps the page small', async (t) => {
  const { page, go, read } = await openLong(t);
  await go();
  const seen = new Set((await drawn(page)).ids);
  let most = 0;
  for (let i = 0; page.reads.length < 3; i++) {
    assert.ok(i < 60, 'older pages are fetched');
    const [first] = (await drawn(page)).ids;
    const button = more(page, 'Show earlier');
    await button.scrollIntoViewIfNeeded();
    const before = await topOf(page, first);
    await button.tap();
    await page.waitForFunction((x) => document.querySelector('.chapter').dataset.id !== x, first);
    assert.ok(Math.abs(await topOf(page, first) - before) < 2, `press ${i + 1} moved the page`);
    const now = await drawn(page);
    for (const id of now.ids) seen.add(id);
    most = Math.max(most, now.elements);
  }
  t.diagnostic(`at most ${most} elements on the page`);
  assert.ok(most < 2500);
  // Every event from the oldest one drawn to the newest was on the page once (an answered question is two of them).
  const all = [];
  for (let r = await read(); ; r = await read(`?before=${r.first}`)) { all.unshift(...r.events.map((e) => e.id)); if (all.includes([...seen].sort()[0])) break; }
  assert.deepEqual([...seen].sort(), all.slice(all.indexOf([...seen].sort()[0])));

  const last = (await drawn(page)).ids.at(-1);
  await more(page, 'Show later').scrollIntoViewIfNeeded();
  const before = await topOf(page, last);
  await more(page, 'Show later').tap();
  await page.waitForFunction((x) => [...document.querySelectorAll('.chapter')].at(-1).dataset.id !== x, last);
  assert.ok(Math.abs(await topOf(page, last) - before) < 2);
  await done(page);
});

test('what the hub left out is said where it is missing, and how much', async (t) => {
  const { page, go, read } = await openLong(t);
  let cut;
  for (let r = await read(); !(cut = r.events.find((e) => e.kind === 'agent.cut')); r = await read(`?before=${r.first}`));
  await go(`/at/${cut.id}`);
  await page.waitForSelector('.marked');
  assert.match(await page.locator('.marked').innerText(), /^118 MB of what the agent printed was left out here \(1,843 pieces\)\./);
  await done(page);
});

test('a link to an older moment finds it, marks it, and says so when it is gone', async (t) => {
  const { h, page, go } = await openLong(t);
  await page.goto(`${h.url}/#/record`);
  await page.getByRole('link', { name: LONG }).tap();
  const marked = page.locator('.marked');
  await marked.waitFor();
  assert.match(await marked.innerText(), /^Priya Nair allowed it once/);
  assert.match(await page.locator('.story').innerText(), /npm test -- page-100/);
  const middle = () => marked.evaluate((el) => { const r = el.getBoundingClientRect(); return r.top >= 0 && r.bottom <= innerHeight; });
  assert.ok(await middle(), 'it is in view');
  assert.ok((await drawn(page)).elements < 1200);

  await page.reload();
  await marked.waitFor();
  assert.ok(await middle(), 'and again after a reload');
  await page.locator('.line a').first().tap(); // the time of a line is a link to it
  await page.waitForFunction(() => /npm test/.test(document.querySelector('.marked').innerText));

  await go('/at/999999999999');
  await page.getByText('is not in the story any more').waitFor();
  assert.match(await page.locator('.chapter').last().innerText(), /^Page 3100 is done/);
  await done(page);
});

test('a very long text and a list of steps open only when asked', async (t) => {
  const { h, page, go, read } = await openLong(t);
  const big = (await read('?after=0')).events.find((e) => e.data?.text?.length > 50000) || (await read(`?after=${(await read('?after=0')).last}`)).events.find((e) => e.data?.text?.length > 50000);
  await go(`/at/${big.id}`);
  const box = page.locator('.marked');
  await box.waitFor();
  assert.ok((await box.innerText()).length < 9000);
  assert.match(await box.innerText(), /, line 1000: [^\n]+$/, 'its end is there');
  await box.getByRole('button', { name: /^Show the middle \([\d,]+ more letters\)/ }).tap();
  await page.waitForFunction(() => document.querySelector('.marked').textContent.length > 50000);
  await page.goto(h.url);
  await page.getByRole('link', { name: 'Read it and approve' }).first().tap();
  await page.locator('#tab-story').tap();
  const steps = page.locator('details.steps').first();
  assert.equal(await steps.locator('.step').count(), 0);
  await steps.locator('summary').tap();
  await steps.getByText('Read src/tickets/print.ts').waitFor();
  await done(page);
});

test('when the hub lets go of text while the page is away, the story says so at that place', async (t) => {
  const { h, page, go } = await openLong(t, { talk: 40 });
  await go();
  await page.route(/tasks\/[^/]+[?]after=/, async (route) => {
    const res = await route.fetch();
    const body = await res.json();
    body.events.splice(0, 5); // the last thing the page has, and four after it
    await route.fulfill({ response: res, json: body });
  });
  h.cut();
  await page.getByText('Some of what the agent printed was left out here.').waitFor();
  page.problems = page.problems.filter((p) => !/ERR_CONNECTION|ERR_EMPTY|ERR_INCOMPLETE|Failed to fetch/.test(p));
  await done(page);
});

test('an agent that keeps printing does not move or slow the page of someone reading', async (t) => {
  const { page, go } = await openLong(t, { talk: 15 });
  await go();
  await more(page, 'Show earlier').tap();
  await page.waitForTimeout(200);
  const id = await page.evaluate(() => { const c = document.querySelectorAll('.chapter')[6]; c.scrollIntoView(); return c.dataset.id; });
  const before = await topOf(page, id);
  const r = await page.evaluate(async () => {
    const gaps = [];
    let last = performance.now();
    const end = last + 5000;
    await new Promise((ok) => { const f = (now) => { gaps.push(now - last); last = now; now < end ? requestAnimationFrame(f) : ok(); }; requestAnimationFrame(f); });
    gaps.sort((a, b) => a - b);
    return { median: gaps[gaps.length >> 1], p95: gaps[Math.floor(gaps.length * 0.95)] };
  });
  const now = await drawn(page);
  t.diagnostic(JSON.stringify({ ...r, elements: now.elements }));
  assert.ok(Math.abs(await topOf(page, id) - before) < 2, 'the reading place holds');
  assert.ok(now.elements < 2500);
  assert.ok(r.p95 < 60, `95 of 100 frames under 60 ms, got ${r.p95}`);
  await more(page, 'Show later').waitFor();
  await more(page, 'Go to the newest').click();
  await page.waitForFunction(() => /^Page 3[2-9]/.test([...document.querySelectorAll('.chapter')].at(-1).innerText));
  await done(page);
});

test('a page left open on an agent that prints without end takes in only so much, and can go on from there', async (t) => {
  const { page, go } = await openLong(t, { talk: 15, lines: 1000 });
  await go();
  const held = () => page.evaluate(async () => { const { S } = await import('./js/store.js'); return S.open.pages.reduce((n, p) => n + p.size, 0) / 1e6; });
  const last = () => page.evaluate(() => Number([...document.querySelectorAll('.told')].at(-1).innerText.match(/^Page (\d+)/)[1]));
  let full = 0;
  for (let now; (now = await held()) !== full; full = now) await page.waitForTimeout(1000);
  assert.equal(await held(), full);
  assert.ok(full < 10, `${full} MB is held`);
  const seen = [];
  while (await last() < 3100 + 170) { // more than was held
    const had = await last();
    await more(page, 'Show later').click();
    await page.waitForFunction((x) => Number([...document.querySelectorAll('.told')].at(-1).innerText.match(/^Page (\d+)/)[1]) > x, had);
    seen.push(...await page.evaluate(() => [...document.querySelectorAll('.told')].map((e) => Number(e.innerText.match(/^Page (\d+)/)[1]))));
  }
  const all = [...new Set(seen)].sort((a, b) => a - b);
  assert.equal(all.at(-1) - all[0] + 1, all.length, 'nothing is missing in between');
  assert.ok(await held() < 10);
  const had = await last();
  await more(page, 'Go to the newest').click();
  await page.waitForFunction((x) => Number([...document.querySelectorAll('.told')].at(-1)?.innerText.match(/^Page (\d+)/)[1]) > x + 20, had);
  await done(page);
});

for (const how of ['cut', 'behind']) {
  test(`a long job goes on with nothing missing after ${how === 'cut' ? 'a lost connection' : 'the page fell too far behind'}`, async (t) => {
    const { h, page, go } = await openLong(t, { talk: 40 });
    await go();
    await page.waitForTimeout(300);
    const last = await page.evaluate(() => Number([...document.querySelectorAll('.told')].at(-1).innerText.match(/^Page (\d+)/)[1]));
    const said = page.waitForSelector('.lost', { timeout: 8000 }).then(() => true, () => false);
    h[how]();
    await page.waitForFunction((had) => { const n = [...document.querySelectorAll('.told')].map((e) => Number(e.innerText.match(/^Page (\d+)/)[1])); return !document.querySelector('.lost') && n.at(-1) > had + 40 && n.every((x, i) => i === 0 || x === n[i - 1] + 1); }, last);
    assert.ok(page.reads.some((q) => q.startsWith('?after=')), 'only what was missed is read');
    assert.equal(await said, how === 'cut', 'only a lost connection is called one');
    assert.equal(await page.locator('.cut').count(), 0);
    page.problems = page.problems.filter((p) => !/ERR_CONNECTION|ERR_EMPTY|ERR_INCOMPLETE|Failed to fetch/.test(p));
    await done(page);
  });
}

test('500 tasks stay smooth while agents talk', async (t) => {
  const { url } = await hub(t);
  const page = await open(`${url}/?sample=1&many=500`);
  await page.waitForSelector('.rows .row');
  const r = await page.evaluate(async () => {
    const gaps = [];
    let last = performance.now();
    const end = last + 4000;
    await new Promise((ok) => { const f = (now) => { gaps.push(now - last); last = now; scrollBy(0, 25); now < end ? requestAnimationFrame(f) : ok(); }; requestAnimationFrame(f); });
    gaps.sort((a, b) => a - b);
    return { rows: document.querySelectorAll('.row').length, median: gaps[gaps.length >> 1], p95: gaps[Math.floor(gaps.length * 0.95)] };
  });
  t.diagnostic(JSON.stringify(r));
  assert.ok(r.rows > 400);
  assert.ok(r.p95 < 60, `95 of 100 frames under 60 ms, got ${r.p95}`);
  await done(page);
});

test('keyboard: new task, moving, help, approve', async (t) => {
  const { url } = await hub(t);
  const page = await open(url);
  await page.keyboard.press('?');
  await page.locator('dialog[open]').waitFor();
  await page.keyboard.press('Escape');
  await page.locator('dialog').waitFor({ state: 'detached' });
  await page.keyboard.press('j');
  await page.keyboard.press('j');
  assert.equal(await page.evaluate(() => document.activeElement.hasAttribute('data-nav')), true);
  await page.keyboard.press('/');
  assert.equal(await page.evaluate(() => document.activeElement.id), 'search');
  await page.keyboard.press('Escape');
  await page.keyboard.press('n');
  await page.waitForSelector('#prompt');
  await page.goto(`${url}/#/`);
  await named(page, 'hour late in winter').click();
  await page.waitForSelector('[data-test=approve]');
  await page.locator('h1').focus();
  await page.keyboard.press('a');
  assert.equal(await page.evaluate(() => document.activeElement.dataset.test), 'approve');
  await done(page);
});

test('first run: a job is the first thing asked, and someone who only looks cannot act', async (t) => {
  const first = await hub(t, { scene: 'first', speed: 10 });
  const page = await open(first.url);
  await page.waitForFunction(() => document.activeElement.id === 'prompt');
  await page.keyboard.type('Add a test for the fares');
  await page.keyboard.press('Control+Enter');
  await page.waitForSelector('.task');
  await done(page);
  const empty = await open((await hub(t, { scene: 'empty', speed: 20 })).url);
  await empty.getByRole('button', { name: 'Connect a machine' }).click();
  assert.match(await empty.locator('.copy').innerText(), /gatehouse join https:/);
  await empty.waitForSelector('[data-test=project-path]');
  await done(empty);
  const looker = await open((await hub(t, { scene: 'viewer' })).url);
  assert.equal(await looker.locator('[data-test=ask-allow], [data-test=new-task]').count(), 0);
  await done(looker);
});

test('sign in, sign up and invitation', async (t) => {
  const { url } = await hub(t, { scene: 'signedout' });
  const page = await open(url, { width: 390 });
  await page.fill('#f-email', 'robin@example.com');
  await page.fill('#f-password', 'wrong password');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  assert.match(await page.locator('[role=alert]').innerText(), /do not match/);
  await page.fill('#f-password', 'a right long password');
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  await page.waitForSelector('.board');
  await done(page);
});

test('a new board is set up from its link only', async (t) => {
  const { url } = await hub(t, { scene: 'setup' });
  const page = await open(url, { width: 390 });
  assert.match(await page.locator('h1').innerText(), /This board is new/);
  await page.goto(`${url}/#/setup/abc`);
  await page.fill('#f-name', 'Robin');
  await page.fill('#f-email', 'robin@example.com');
  await page.fill('#f-org', 'Northquay');
  await page.fill('#f-password', 'a right long password');
  const sent = page.waitForRequest((r) => r.url().endsWith('/api/signup'));
  await page.getByRole('button', { name: 'Create the team' }).click();
  assert.equal((await sent).postDataJSON().setup, 'abc');
  await page.waitForSelector('.board');
  await done(page);
});

for (const scene of ['all', 'signedout']) {
  test(`a key left by a local page does not lock a team's board (${scene})`, async (t) => {
    const { url } = await hub(t, { scene });
    const page = await open(url);
    await page.evaluate(() => localStorage.setItem('gh_key', 'left-over'));
    await page.reload();
    await page.waitForSelector('h1');
    assert.equal(await page.evaluate(() => localStorage.getItem('gh_key')), null);
    const write = page.waitForResponse((r) => r.request().method() === 'POST');
    if (scene === 'all') await page.locator('[data-test=ask-allow]').first().click();
    else {
      await page.fill('#f-email', 'robin@example.com');
      await page.fill('#f-password', 'a right long password');
      await page.locator('.door .btn.main').click();
    }
    assert.equal((await write).status(), 200);
    await done(page);
  });
}

test('a local page keeps its key', async (t) => {
  const { url } = await hub(t, { scene: 'local' });
  const page = await open(`${url}/#key=mine`);
  await page.waitForTimeout(300);
  assert.equal(await page.evaluate(() => localStorage.getItem('gh_key')), 'mine');
  await done(page);
});

for (const width of [360, 1440]) {
  test(`a file that cannot be shown is unmissable in the change and at the button (${width})`, async (t) => {
    const { url } = await hub(t, { speed: 20 });
    const page = await open(`${url}/#/new`, { width });
    await page.locator('.pick', { hasText: 'Work on its own' }).click();
    await page.fill('#prompt', 'Swap the logo');
    await page.click('[data-test=start]');
    await page.waitForSelector('.task[data-state=ready]');
    const file = page.locator('.file').first(); // it comes before what can be read
    await file.getByText('You cannot see here what changed in this file.').waitFor();
    assert.match(await file.innerText(), /public\/img\/logo\.png[\s\S]*Not shown[\s\S]*This is not text\. Open it on studio-mac/);
    await page.getByRole('alert').getByText('1 changed file cannot be shown here.').waitFor();
    const box = page.locator('.approve');
    assert.match(await box.innerText(), /You have not seen one changed file[\s\S]*logo\.png/);
    assert.ok(await page.locator('[data-test=approve]').isDisabled());
    await page.locator('#tab-story').click();
    assert.equal(await box.locator('[data-test=unseen]').count(), 1);
    await page.click('[data-test=approve-anyway]');
    assert.equal(await box.locator('[data-test=unseen]').count(), 1);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await done(page);
  });
}

test('a merge that is waiting can be stopped', async (t) => {
  const { url } = await hub(t, { scene: 'all' });
  const page = await open(url);
  await named(page, 'Hide sold-out').click();
  await page.click('[data-test=stop-merge]');
  await page.waitForSelector('.task[data-state=stopped]');
  assert.equal(await page.locator('[data-test=stop-merge]').count(), 0);
  await done(page);
});

// The notes the machine adds to a question it had to shorten, word for word from its own code.
const limits = await readFile(new URL('../../internal/agent/limits.go', import.meta.url), 'utf8');
const [NO_LIST, CUT] = [/"\\n(\[Its list of choices[^"]*)"/, /"\\n(\[This is too long[^"]*)"/].map((r) => r.exec(limits)[1]);
const lines = (n, text) => Array.from({ length: n }, (_, i) => `${text} ${i}`).join('\n');

// Opens a task whose agent asks this, and keeps what is answered.
async function asked(t, ask, size) {
  const { url } = await hub(t, { scene: 'all' });
  const page = await open(url, size);
  const q = { id: 'ask-long', title: 'Run a command?', kind: 'permission', danger: false, choices: ['allow', 'allow_always', 'deny'], ...ask };
  await page.route(/\/api\/(state|tasks\/[^/]+)$/, async (route) => {
    const res = await route.fetch();
    const d = await res.json();
    for (const x of d.tasks || [d.task]) if (x.title.startsWith('Let people ask')) x.asks = [q];
    d.events?.push({ id: 'long', runner: 'r', seq: 9000, task: d.task.id, kind: 'ask.opened', at: new Date().toISOString(), actor: { type: 'agent', id: 'claude' }, data: q });
    await route.fulfill({ response: res, json: d });
  });
  page.answers = [];
  await page.route('**/api/asks/*', (route) => { page.answers.push(route.request().postDataJSON()); return route.fulfill({ json: { ok: true, online: true } }); });
  await page.reload();
  return page;
}
const fits = (page, what) => page.locator(what).evaluate((el) => { const r = el.getBoundingClientRect(); return r.top >= 0 && r.bottom <= innerHeight; });

for (const size of [PHONE, { width: 1440, height: 900 }]) {
  test(`a question that was cut says so beside its buttons (${size.width})`, async (t) => {
    const page = await asked(t, { danger: true, detail: `${lines(2600, 'echo a long line of text')}\n${CUT}` }, size);
    const card = page.locator('[data-ask=ask-long]');
    assert.match(await card.locator('[data-test=cut]').innerText(), /You are not seeing all of this[\s\S]*Only the beginning is shown/); // on the board
    await named(page, 'Let people ask').click();
    await page.locator('.asks [data-test=cut]').waitFor();
    for (const what of ['.asks [data-test=cut]', '[data-test=ask-allow]', '[data-test=ask-deny]']) assert.ok(await fits(page, what), `${what} is on the screen without scrolling`);
    const box = card.locator('.command');
    assert.ok(await box.evaluate((el) => { el.scrollTop = 1e6; return el.scrollTop > 1000 && el.scrollWidth <= el.clientWidth; }), 'it scrolls inside itself, and only down');
    assert.ok(!(await box.innerText()).includes('too long to show'));
    assert.ok((await card.getAttribute('aria-label')).length < 200);
    assert.ok(await page.locator('.story').evaluate((el) => el.scrollHeight < 3000), 'the story does not print all of it');
    await page.click('[data-test=ask-allow]');
    assert.equal(page.answers.length, 0);
    await card.getByRole('button', { name: 'Yes, without seeing all of it' }).click();
    await card.getByText('carries on').waitFor();
    assert.deepEqual(page.answers, [{ choice: 'allow' }]);
    await done(page);
  });
}

test('a long question that is all there says how long it is, and does not claim to be cut', async (t) => {
  const page = await asked(t, { title: 'Change a file?', detail: `src/a.ts\n${lines(900, '+new line')}` }, PHONE);
  await named(page, 'Let people ask').click();
  await page.locator('.asks').getByText('901 lines. Scroll in the box to read all of it.').waitFor();
  assert.equal(await page.locator('[data-test=cut]').count(), 0);
  assert.ok(await fits(page, '[data-test=ask-allow]'));
  await done(page);
});

test('what a typed script is for is said beside the exact command, and too many questions show the way to fewer', async (t) => {
  const script = "python3 - <<'E'\nprint(1)\nE";
  const page = await asked(t, { detail: script, short: 'a Python script: Print a number', says: 'Print a number', danger: false }, PHONE);
  await named(page, 'Let people ask').click();
  const card = page.locator('.asks [data-ask=ask-long]');
  await card.locator('[data-test=says]').getByText('Claude says it is for: Print a number').waitFor();
  assert.equal((await card.locator('.command').innerText()).trim(), script);
  await page.locator('.story').getByText('Claude asked: run a Python script: Print a number').waitFor();
  assert.equal(await page.locator('[data-test=tired]').count(), 0);
  const id = await page.evaluate(() => location.hash.split('/')[2]);
  await page.evaluate(async (k) => { const { set } = await import('./js/parts.js'); set(k, 2); }, `asked-${id}`);
  await page.locator('[data-test=tired]').getByText('Work on its own').waitFor();
  await done(page);
});

for (const [name, uses, sum, note] of [
  ['one agent gives a price and one does not', [['claude', 0.65], ['codex', 0]], '$0.65', /^Without Codex, which does not say what its work costs\. This is the pay-as-you-go price\. On a Claude plan/],
  ['a price comes later than the count', [['claude', 0], ['claude', 0.2]], '$0.20', /^This is the pay-as-you-go price/],
  ['nobody gives a price', [['codex', 0], ['gemini', 0]], 'Not known', /^Codex and Gemini do not say what their work costs\.$/],
  ['another agent gives one', [['grok', 0.1]], '$0.10', null],
]) {
  test(`the cost says what it leaves out: ${name}`, async (t) => {
    const { url } = await hub(t, { scene: 'all' });
    const page = await open(url, PHONE);
    await page.route(/\/api\/(state|tasks\/[^/]+)$/, async (route) => {
      const res = await route.fetch();
      const d = await res.json();
      const usd = uses.reduce((n, u) => n + u[1], 0);
      for (const x of d.tasks || [d.task]) if (x.title.startsWith('Let staff refund')) x.usage = { input_tokens: 5000, output_tokens: 10, usd };
      uses.forEach(([id, price], i) => d.events?.push({ id: `u${i}`, runner: 'r', seq: 9000 + i, task: d.task.id, kind: 'agent.usage', at: new Date().toISOString(), actor: { type: 'agent', id }, data: { input_tokens: 1000, output_tokens: 5, usd: price } }));
      await route.fulfill({ response: res, json: d });
    });
    await page.reload();
    await named(page, 'Let staff refund').click();
    await page.locator('.facts').getByText(sum, { exact: true }).waitFor();
    if (note) assert.match(await page.locator('[data-test=cost-note]').innerText(), note);
    else assert.equal(await page.locator('[data-test=cost-note]').count(), 0);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'nothing sticks out sideways');
    if (process.env.SHOT && sum === '$0.65') await page.locator('.task-side').screenshot({ path: process.env.SHOT });
    await done(page);
  });
}

test('a step that did not work is told once', async (t) => {
  const { url } = await hub(t, { scene: 'all' });
  const page = await open(url);
  await page.route(/\/api\/tasks\/[^/]+$/, async (route) => {
    const res = await route.fetch();
    const d = await res.json();
    [['Bash', 'Running npm test', 'started'], ['Bash', 'Ran npm test', 'ok'], ['Bash', 'Running make all', 'started'], ['Bash', 'Did not work: make all', 'error'], ['Edit', 'Changing a.ts', 'started'], ['Edit', 'Could not change a.ts', 'error']]
      .forEach(([name, summary, status], i) => d.events.push({ id: `s${i}`, runner: 'r', seq: 9000 + i, task: d.task.id, kind: 'agent.tool', at: new Date().toISOString(), actor: { type: 'agent', id: 'claude' }, data: { name, summary, status } }));
    d.events.push({ id: 'end', runner: 'r', seq: 9100, task: d.task.id, kind: 'agent.text', at: new Date().toISOString(), actor: { type: 'agent', id: 'claude' }, data: { text: 'All said.' } });
    await route.fulfill({ response: res, json: d });
  });
  await named(page, 'Let people ask').click();
  await page.getByText('All said.').waitFor();
  const last = page.locator('.story details.steps', { hasText: 'did not work' }).last();
  assert.match(await last.locator('summary').innerText(), /2 did not work/);
  await last.locator('summary').click();
  await last.getByText('Did not work: make all').waitFor();
  assert.equal(await last.getByText('Running make all').count() + await last.getByText('Changing a.ts').count(), 0);
  await done(page);
});

test('how much it asks is remembered for a project, and not carried to another', async (t) => {
  const { url } = await hub(t);
  const page = await open(`${url}/#/new`);
  const on = (name) => page.locator('.pick[data-on=true]', { hasText: name }).waitFor();
  await page.locator('.pick', { hasText: 'ferry-booking' }).click();
  await page.locator('.pick', { hasText: 'Work on its own' }).click();
  await page.fill('#prompt', 'Fix the date on the receipt.');
  await page.click('[data-test=start]');
  await page.waitForFunction(() => location.hash.startsWith('#/task/'));
  await page.goto(`${url}/#/new`);
  await page.reload();
  await page.locator('.pick', { hasText: 'ferry-booking' }).click();
  await on('Work on its own');
  await page.locator('.pick', { hasText: 'timetable-api' }).click();
  await on('Ask me first');
  await done(page);
});

for (const [name, ask] of [
  ['left out because it is too long', { detail: `Pick one.\n${lines(1500, '- sailing')}\n${NO_LIST}`, choices: null }],
  ['left out of a question that was cut too', { detail: `${lines(1500, '- sailing')}\n${CUT}\n${NO_LIST}`, choices: null }],
  ['simply missing', { detail: 'Which one?', choices: undefined }],
  ['very long, but there', { detail: 'Which one?', choices: lines(300, 'the sailing number').split('\n') }],
]) {
  test(`a question can be answered in your own words when its list is ${name}`, async (t) => {
    const page = await asked(t, { kind: 'question', title: 'Which sailing?', ...ask }, PHONE);
    await named(page, 'Let people ask').click();
    const card = page.locator('.asks [data-ask=ask-long]');
    await card.locator('.reply input').waitFor();
    assert.equal(await card.getByText('Answer in your own words.').count(), ask.detail.includes(NO_LIST) ? 1 : 0);
    assert.equal(await card.locator('[data-test=cut]').count(), ask.detail.includes(CUT) ? 1 : 0);
    assert.ok(await fits(page, '.asks .reply button'), 'the answer field is on the screen');
    await card.locator('.reply input').fill('The nine o clock one');
    await card.getByRole('button', { name: 'Send', exact: true }).click();
    await card.getByText('carries on').waitFor();
    assert.deepEqual(page.answers, [{ choice: '', text: 'The nine o clock one' }]);
    await done(page);
  });
}

test('an approval that no longer counts says truly whether the code changed', async (t) => {
  const { url } = await hub(t, { scene: 'all' });
  const page = await open(url);
  await page.route(/\/api\/tasks\/[^/]+$/, async (route) => {
    const res = await route.fetch();
    const d = await res.json();
    const at = new Date().toISOString();
    ['aaaa', 'bbbb'].forEach((head, i) => d.events.push({ id: `void-${i}`, runner: 'r', seq: 9000 + i, task: d.task.id, kind: 'gate.void', at, actor: { type: 'system', id: 'r' }, data: { old_head: 'aaaa', new_head: head } }));
    await route.fulfill({ response: res, json: d });
  });
  await named(page, 'Fix sailing times').click();
  await page.locator('#tab-story').click();
  await page.locator('.line', { hasText: 'no longer counts' }).nth(1).waitFor();
  assert.deepEqual(await page.locator('.line', { hasText: 'no longer counts' }).locator('> span').allInnerTexts(), [
    'The approval no longer counts, though the code did not change. It has to be approved again.',
    'The code changed after the approval, so it no longer counts. It has to be approved again.']);
  await done(page);
});

test('approved while the machine is away: it says it waits, and can be taken back', async (t) => {
  const { url } = await hub(t, { scene: 'all' });
  const page = await open(url);
  // The machine drops out: the hub says so, takes the approval, and nothing merges yet.
  let approved = false;
  await page.route(/\/api\/(state|tasks\/[^/]+)$/, async (route) => {
    const res = await route.fetch();
    const d = await res.json();
    for (const r of d.runners || []) r.online = false;
    for (const x of d.tasks || [d.task]) if (x.state === 'ready' && approved) Object.assign(x, { can_approve: false, can_override: false });
    await route.fulfill({ response: res, json: d });
  });
  await page.route('**/approve', (route) => { approved = true; return route.fulfill({ json: { ok: true, online: false } }); });
  await page.route('**/stop', (route) => route.fulfill({ json: { ok: true, online: false } }));
  await page.reload();
  await named(page, 'Fix sailing times').click();
  await page.click('[data-test=approve]:not(:disabled)');
  await page.getByRole('heading', { name: 'Approved, waiting for studio-mac' }).waitFor();
  assert.deepEqual(await page.locator('.cond .tag').last().innerText(), 'Approved');
  assert.doesNotMatch(await page.locator('.gate').innerText(), /merging|Your turn/i);
  await page.goto(`${url}/#/`);
  await page.locator('.row', { hasText: 'Fix sailing times' }).getByText('Approved, and not merged yet').waitFor();
  await named(page, 'Fix sailing times').click();
  await page.click('[data-test=stop-merge]');
  await page.getByText('The approval is taken back.').waitFor();
  await done(page);
});

test('changing a password: the old one is needed, and a wrong one is said plainly', async (t) => {
  const { url } = await hub(t);
  const page = await open(`${url}/#/you`, { width: 360 });
  await page.getByRole('button', { name: 'Change my password' }).click();
  await page.fill('#f-fresh', 'short');
  await page.getByRole('button', { name: 'Change it' }).click();
  await page.getByText('needs at least 10 characters').waitFor();
  await page.fill('#f-fresh', 'a brand new password');
  await page.fill('#f-old', 'wrong password');
  await page.getByRole('button', { name: 'Change it' }).click();
  await page.getByText('That is not the password you have now.').waitFor();
  await page.fill('#f-old', 'a right long password');
  const sent = page.waitForRequest((r) => r.url().endsWith('/api/me/password'));
  await page.getByRole('button', { name: 'Change it' }).click();
  assert.deepEqual((await sent).postDataJSON(), { password: 'a brand new password', old: 'a right long password' });
  await page.getByText('Every other browser is signed out').waitFor();
  await page.getByText('1 passkey can still sign in').waitFor();
  await done(page);
});

test('a reset link is offered only where the hub allows it, and opens a page that signs in', async (t) => {
  const { url } = await hub(t);
  const page = await open(`${url}/#/people`);
  const row = (name) => page.locator('.person', { hasText: name });
  await row('Priya Nair').getByRole('button', { name: 'Make a reset link' }).click();
  await row('Priya Nair').getByText('/reset?token=').waitFor();
  assert.equal(await row('Jonas Weber').getByRole('button', { name: 'Make a reset link' }).count(), 0);
  await done(page);

  const away = await hub(t, { scene: 'signedout' });
  const door = await open(`${away.url}/#/reset/old`, { width: 360 });
  await door.getByText('This link was used or has run out.').waitFor();
  await door.goto(`${away.url}/#/reset/abc`);
  await door.getByText('A new password does not remove it.').waitFor();
  await door.fill('#f-password', 'a brand new password');
  const sent = door.waitForRequest((r) => r.method() === 'POST');
  await door.getByRole('button', { name: 'Save and sign in' }).click();
  assert.deepEqual((await sent).postDataJSON(), { token: 'abc', password: 'a brand new password' });
  await door.getByRole('heading', { name: 'Passkeys' }).waitFor(); // one passkey still works, so that list opens
  assert.ok(!door.url().includes('abc'));
  await done(door);
});

test('the sample works in a frame on another site, even when storage is blocked', async (t) => {
  const { url } = await hub(t);
  const files = await fetch(`${url}/`).then((r) => r.text());
  assert.ok(!/\b(src|href)="\//.test(files), 'index.html uses relative paths only');
  // The mock forbids framing, as the real hub does, so the demo host is a plain file server.
  const plain = createServer(async (req, res) => {
    if (req.url === '/') return res.setHeader('Content-Type', 'text/html').end('<iframe src="/demo/index.html?sample=1&speed=10" width="1200" height="800" sandbox="allow-scripts"></iframe>');
    const r = await fetch(url + req.url.replace('/demo/', '/'));
    res.writeHead(r.status, { 'Content-Type': r.headers.get('content-type') || 'text/plain', 'Access-Control-Allow-Origin': '*' }).end(Buffer.from(await r.arrayBuffer()));
  });
  await new Promise((ok) => plain.listen(0, '127.0.0.1', ok));
  t.after(() => plain.close());
  browser ??= await chromium.launch();
  const context = await browser.newContext();
  const page = await context.newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  await page.goto(`http://127.0.0.1:${plain.address().port}/`);
  const frame = page.frameLocator('iframe');
  await frame.locator('[data-test=new-task]').click();
  await frame.getByRole('button', { name: 'Tidy up' }).click();
  await frame.locator('[data-test=start]').click();
  await frame.locator('[data-test=ask-allow]').click();
  await frame.locator('[data-test=approve]:not(:disabled)').click();
  await frame.locator('.task[data-state=merged]').waitFor();
  assert.deepEqual(errors, []);
  assert.equal(new URL(page.url()).hash, '');
  await context.close();
});

test('a hunt: start it, watch it, read the proof, and have a bug fixed', async (t) => {
  const { url } = await hub(t);
  for (const width of [390, 1440]) {
    const page = await open(`${url}/?sample=1&speed=12#/new/hunt`, { width });
    await page.getByLabel('What should they look at most?').fill('Everything that touches money.');
    await page.locator('.pick', { hasText: 'A quick look' }).click();
    await page.locator('[data-test=start]').click();
    await page.waitForSelector('h1:has-text("Bug hunt: Everything that touches money")');
    await page.waitForSelector('.areas li[data-state=looking]');
    assert.match(await page.locator('.facts').innerText(), /15 minutes, or \$5/);
    assert.equal(await page.locator('.composer').count(), 0, 'nobody can write to a hunt');
    await page.waitForSelector('.bug[data-bug=B1] >> text=Proven');
    await page.waitForSelector('.hunt-side >> text=2 bugs proven, and 1 more likely.', { timeout: 20000 });
    assert.deepEqual(await page.locator('.bug').evaluateAll((l) => l.map((x) => x.dataset.bug)), ['B1', 'B2', 'B3']);
    await page.locator('.bug[data-bug=B1] summary', { hasText: 'See the proof' }).click();
    assert.match(await page.locator('.bug[data-bug=B1]').innerText(), /add up to 99\.99/);
    await page.locator('summary', { hasText: '2 finds set aside' }).click();
    await page.waitForSelector('text=The router checks the session');
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'it fits');
    await page.locator('.bug[data-bug=B1] [data-test=fix]').click();
    await page.waitForSelector('.bug[data-bug=B1] a:has-text("Open the fix")');
    await page.locator('[data-test=fix]').first().waitFor();
    await page.locator('.bug[data-bug=B1] a:has-text("Open the fix")').click();
    await page.waitForSelector('h1:has-text("Fix: Splitting a fare")');
    await page.locator('.task-head a', { hasText: 'Bug hunt' }).click();
    await page.waitForSelector('.bug[data-bug=B1]');
    await page.locator('[role=tab]', { hasText: 'What happened' }).click();
    await page.waitForSelector('.story >> text=Wrong results: looked through, 1 find');
    await done(page);
  }
});

test('all proven bugs of a hunt can be fixed at once, and a viewer can fix none', async (t) => {
  const { url } = await hub(t);
  const page = await open(`${url}/?sample=1`);
  await named(page, 'Bug hunt in').click();
  await page.locator('[data-test=fix-all]').click();
  await page.waitForFunction(() => document.querySelectorAll('.bug-fix').length === 2);
  assert.equal(await page.locator('[data-test=fix-all]').count(), 0);
  await done(page);
  const looker = await open(`${url}/?sample=1&scene=viewer`);
  await named(looker, 'Bug hunt in').click();
  await looker.waitForSelector('.bug');
  assert.equal(await looker.locator('[data-test^=fix]').count(), 0);
  await done(looker);
});

test('a hunt that ended early says what is left, and goes on', async (t) => {
  const { url } = await hub(t);
  const page = await open(`${url}/?sample=1&speed=6#/new/hunt`);
  await page.locator('[data-test=start]').click();
  await page.waitForSelector('text=/Checking \\d find/');
  await page.locator('button', { hasText: 'Stop this hunt' }).click();
  await page.waitForSelector('.more-hunt >> text=/finds? (is|are) not checked yet/');
  assert.match(await page.locator('.more-hunt').innerText(), /There is more of the project to look at\.[^]*up to 45 more minutes, or \$5 more/);
  await page.locator('[data-test=go-on]').click();
  await page.waitForSelector('.hunt-side >> text=2 bugs proven, and 1 more likely.', { timeout: 20000 });
  assert.equal(await page.locator('.more-hunt').count(), 0);
  await done(page);
});

test('a hunt that was stopped before it began can be started all the same', async (t) => {
  const { url } = await hub(t);
  const page = await open(`${url}/?sample=1&speed=0.05#/new/hunt`);
  await page.locator('[data-test=start]').click();
  await page.locator('button', { hasText: 'Stop this hunt' }).click();
  await page.waitForSelector('.more-hunt >> text=It was stopped before it began.');
  await page.locator('[data-test=go-on]').click();
  await page.locator('button', { hasText: 'Stop this hunt' }).waitFor();
  await done(page);
});
