// Drives large values end to end in real browsers against SQLite: previews in the grid, viewing,
// copying, editing, and downloading a whole value, and the query result that shows previews only.
// Fails on any broken step, page error, or CSP violation.
//
// Usage, from the repository root after `make`:
//   PLAYWRIGHT_DIR=<dir with playwright installed> node web/spikes/large/check.mjs [./tess]
// BROWSERS=webkit limits the runs.
import { spawn, spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { createRequire } from 'node:module';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';

const require = createRequire(path.join(process.env.PLAYWRIGHT_DIR, 'x.js'));
const pw = require('playwright');
const bin = process.argv[2] ?? (process.platform === 'win32' ? './tess.exe' : './tess');

const dir = mkdtempSync(path.join(tmpdir(), 'tess-large-'));
const env = { ...process.env, TESSERA_CONFIG_DIR: dir, TESSERA_PASSPHRASE: 'large-check-only' };
const tess = (args, input = '') => {
  const r = spawnSync(bin, args, { env, input, encoding: 'utf8', maxBuffer: 1 << 28 });
  if (r.status !== 0) throw new Error(`tess ${args.join(' ')}: ${r.stderr}`);
  return r.stdout;
};
tess(['profile', 'add', 'db', '--tile', 'sqlite', '--set', `path=${path.join(dir, 'large.db')}`, '--set', 'create=true']);

// Row 1 is 200,000 characters on two lines, row 2 small, row 3 past the 1 MiB a page shows.
const whole = `first\n${'é"'.repeat(100_000)}`;
// The fixture is written with Node's own SQLite, as a user would with the sqlite3 client.
const sql = (f) => {
  const db = new DatabaseSync(path.join(dir, 'large.db'), { timeout: 5000 });
  try {
    return f(db);
  } finally {
    db.close();
  }
};
const setup = () => sql((db) => db.exec(`DROP TABLE IF EXISTS docs;
  CREATE TABLE docs (id INTEGER PRIMARY KEY, body TEXT, raw BLOB);
  INSERT INTO docs VALUES (1, 'first' || char(10) || replace(hex(zeroblob(100000)), '00', 'é"'), randomblob(100000)), (2, 'small', NULL);
  INSERT INTO docs VALUES (3, hex(zeroblob(3000000)), NULL);`));
const stored = (id) => sql((db) => db.prepare('SELECT body FROM docs WHERE id = ?').get(id).body);

async function check(page, name, step) {
  const cell = (r, c) => page.locator(`.browse .tr[aria-rowindex="${r + 1}"] .td`).nth(c - 1);
  const dialog = page.getByRole('dialog');
  await step('browse shows previews', async () => {
    await page.getByTitle('Open a SQL tab on db').first().click();
    const label = page.locator('button.label', { hasText: 'docs' }).first();
    for (let i = 0; i < 6 && !(await label.isVisible()); i++) {
      const closed = page.getByRole('button', { name: 'Expand' }).first();
      if (await closed.isVisible()) await closed.click();
      await page.waitForTimeout(300);
    }
    await label.click();
    await cell(1, 2).waitFor();
    if ((await page.locator('.browse .td.cut').count()) !== 3) throw new Error(`${await page.locator('.browse .td.cut').count()} previews`);
    if (await cell(2, 2).evaluate((e) => e.classList.contains('cut'))) throw new Error('a small value is marked');
  });
  await step('view fetches all of it', async () => {
    await cell(1, 2).click({ button: 'right' });
    await page.getByRole('menuitem', { name: 'View value' }).click();
    const text = await dialog.locator('pre').textContent();
    if (text !== whole) throw new Error(`viewer shows ${text.length} characters of ${whole.length}`);
    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'detached' });
    if ((await page.locator('.browse .td.cut').count()) !== 2) throw new Error('the fetched value is still a preview');
  });
  await step('a value too large to show downloads', async () => {
    await cell(3, 2).click({ button: 'right' });
    await page.getByRole('menuitem', { name: 'View value' }).click();
    const link = dialog.getByRole('link', { name: 'Download all of it' });
    await link.waitFor({ timeout: 20000 });
    const [file] = await Promise.all([page.waitForEvent('download'), link.click()]);
    const got = readFileSync(await file.path());
    if (got.length !== 6_000_000 || file.suggestedFilename() !== 'body.txt') throw new Error(`${file.suggestedFilename()}: ${got.length} bytes`);
    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'detached' });
  });
  await step('bytes show as hex', async () => {
    await cell(1, 3).click({ button: 'right' });
    await page.getByRole('menuitem', { name: 'View value' }).click();
    await dialog.locator('pre').waitFor();
    if (!(await dialog.locator('pre').textContent()).startsWith('\\x')) throw new Error('bytes are not hex');
    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'detached' });
  });
  await step('edit a whole value', async () => {
    // A fresh page, so the edit itself has to fetch.
    await page.getByTitle('Reload').click();
    await page.waitForFunction(() => document.querySelectorAll('.browse .td.cut').length === 3);
    await cell(1, 2).dblclick();
    const area = dialog.locator('textarea');
    await area.waitFor({ timeout: 10000 });
    if ((await area.inputValue()) !== whole) throw new Error('the editor does not hold the whole value');
    await area.evaluate((e) => {
      e.value = `edited ${e.value}`;
      e.dispatchEvent(new Event('input', { bubbles: true }));
    });
    await dialog.getByRole('button', { name: 'Keep change' }).click();
    await page.getByRole('button', { name: 'Preview and apply…' }).click();
    const sql = await dialog.locator('pre.preview').textContent();
    if (sql.length > 10_000 || !sql.includes('bytes)')) throw new Error(`the preview of the edit is ${sql.length} characters`);
    await dialog.getByRole('button', { name: 'Apply' }).click();
    await dialog.waitFor({ state: 'detached', timeout: 15000 });
    if (stored(1) !== `edited ${whole}`) throw new Error('the stored value is not the edited one');
  });
  await step('a stale guard is a conflict', async () => {
    await page.waitForFunction(() => document.querySelectorAll('.browse .td.cut').length === 3);
    await cell(1, 2).click({ button: 'right' });
    await page.getByRole('menuitem', { name: 'Set NULL' }).click();
    await page.locator('.td.pending').waitFor();
    sql((db) => db.exec(`UPDATE docs SET body = body || '!' WHERE id = 1`));
    await page.getByRole('button', { name: 'Preview and apply…' }).click();
    await dialog.getByRole('button', { name: 'Apply' }).click();
    await dialog.locator('.error-box').waitFor({ timeout: 15000 });
    if (stored(1) !== `edited ${whole}!`) throw new Error('a conflicting edit was written');
    await page.keyboard.press('Escape');
    await dialog.waitFor({ state: 'detached' });
    await page.getByRole('button', { name: 'Discard' }).click();
  });
  await step('small values edit in place', async () => {
    await cell(2, 2).dblclick();
    await page.locator('.grid textarea').fill('tiny');
    await page.keyboard.press('Enter');
    await page.getByRole('button', { name: 'Preview and apply…' }).click();
    await dialog.getByRole('button', { name: 'Apply' }).click();
    await dialog.waitFor({ state: 'detached', timeout: 15000 });
    if (stored(2) !== 'tiny') throw new Error(`stored ${stored(2)}`);
  });
  await step('a query result has previews, and exports in full', async () => {
    await page.getByRole('button', { name: 'New query tab for db' }).click();
    const pane = page.locator('.pane.on');
    await pane.locator('.cm-content').click();
    await page.keyboard.insertText('SELECT body FROM docs WHERE id = 3');
    await page.keyboard.press('Control+Enter');
    await pane.locator('.td.cut').waitFor({ timeout: 10000 });
    await pane.getByRole('button', { name: /^Export result/ }).click();
    if (!(await page.getByRole('menuitem', { name: /^CSV( |$)/ }).isDisabled())) throw new Error('a file of previews can be saved');
    const [file] = await Promise.all([page.waitForEvent('download'), page.getByRole('menuitem', { name: /^All rows as CSV( |$)/ }).click()]);
    if (readFileSync(await file.path(), 'utf8').trim().replace(/\s+/, ',') !== `body,${'0'.repeat(6_000_000)}`) throw new Error('the export is not whole');
    await pane.locator('.td.cut').click();
    await page.keyboard.press('Control+c');
    await page.getByText('Only a preview of this value is loaded').waitFor({ timeout: 5000 });
  });
}

const results = [];
for (const name of (process.env.BROWSERS ?? 'chromium,firefox,webkit').split(',')) {
  setup();
  const srv = spawn(bin, ['serve', '--no-browser'], { env });
  const url = await new Promise((resolve, reject) => {
    let out = '';
    const take = (b) => {
      out += b;
      const m = out.match(/https?:\/\/\S+/);
      if (m) resolve(m[0]);
    };
    srv.stdout.on('data', take);
    srv.stderr.on('data', take);
    srv.on('exit', (c) => reject(new Error(`serve exited ${c}: ${out}`)));
  });
  let browser;
  try {
    browser = await pw[name].launch();
  } catch (e) {
    srv.kill();
    results.push({ name, skipped: e.message.split('\n')[0] });
    continue;
  }
  const page = await (await browser.newContext({ acceptDownloads: true, viewport: { width: 1400, height: 900 } })).newPage();
  const problems = [];
  const steps = [];
  await page.addInitScript(() => {
    window.__csp = [];
    document.addEventListener('securitypolicyviolation', (e) => window.__csp.push(`${e.violatedDirective} blocked ${e.blockedURI || 'inline'}`));
  });
  page.on('pageerror', (e) => {
    if (!/^ResizeObserver loop/.test(e.message)) problems.push(`page error: ${e.message}`);
  });
  const step = async (what, f) => {
    if (problems.length) return; // later steps depend on earlier ones
    try {
      await f();
      steps.push(what);
    } catch (e) {
      problems.push(`${what}: ${e.message.split('\n')[0]}`);
      await page.screenshot({ path: path.join(dir, `${name}.png`) }).catch(() => {});
    }
  };
  await page.goto(url);
  await check(page, name, step);
  for (const v of await page.evaluate(() => window.__csp)) problems.push(`CSP: ${v}`);
  await browser.close();
  // Windows cannot remove the SQLite file while the server still has it open.
  await new Promise((resolve) => {
    srv.once('exit', resolve);
    srv.kill();
  });
  results.push({ name, steps, problems });
}

let failed = false;
for (const r of results) {
  if (r.skipped) {
    console.log(`${r.name}: skipped, ${r.skipped}`);
    continue;
  }
  console.log(`${r.name}: ${r.problems.length ? 'FAIL' : 'ok'} (${r.steps.join(', ')})`);
  for (const p of r.problems) console.log(`  ${p}`);
  failed ||= r.problems.length > 0;
}
if (!failed) rmSync(dir, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 });
else console.log(`screenshots in ${dir}`);
process.exit(failed ? 1 : 0);
