// The newcomer in a real browser: open the address, type a job, press Start, Allow, Approve. Prints the merge commit.
// NODE_PATH=$(npm root -g) node browser.js http://127.0.0.1:4717/open?token=... [folder for pictures]
const { chromium } = require('playwright');

(async () => {
  const [url, shots] = process.argv.slice(2);
  const browser = await chromium.launch({ channel: process.env.BROWSER_CHANNEL || undefined, args: ['--no-sandbox'] });
  const page = await browser.newPage({ viewport: { width: 1200, height: 900 } });
  page.setDefaultTimeout(120000);
  const errors = [];
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
  let n = 0;
  const shot = (name) => shots && page.screenshot({ path: `${shots}/${++n}-${name}.png`, fullPage: true });
  const use = (name) => page.locator(`[data-test="${name}"]`).first();
  try {
    await page.goto(url);
    const prompt = use('task-prompt');
    await prompt.or(use('new-task')).first().waitFor();
    if (!(await prompt.isVisible())) await use('new-task').click();
    await shot('start');
    await prompt.fill('Add a short note that says hello.');
    await use('start').click();
    await use('ask-allow').waitFor();
    await shot('question');
    await use('ask-allow').click();
    await page.locator('[data-test="approve"]:enabled').first().waitFor();
    await shot('ready');
    await use('approve').click();
    await page.locator('[data-state="merged"]').first().waitFor();
    await shot('merged');
    if (errors.length) throw new Error('the page had errors: ' + errors.join('; '));
    // The page keeps its key in its own storage; use it to ask which commit was merged.
    const commit = await page.evaluate(async () => {
      const id = document.querySelector('[data-task]').dataset.task;
      const r = await fetch(`/api/tasks/${encodeURIComponent(id)}`, { headers: { 'X-Gatehouse': localStorage.getItem('gh_key') } });
      return (await r.json()).task.merge.commit;
    });
    console.log(commit);
  } catch (e) {
    await shot('failed');
    console.error(String(e), errors.join('; '));
    process.exitCode = 1;
  }
  await browser.close();
})();
