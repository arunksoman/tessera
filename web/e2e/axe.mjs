// Runs axe on the real app, every screen in the light and the dark theme, with WCAG 2.2 A and AA
// rules, contrast included. Fails on any violation.
//
// Usage, from the repository root after `make` and `npm ci` in web/e2e:
//   node web/e2e/axe.mjs [./tess]
import { readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { chromium } from 'playwright';
import { demo, openTable, runSQL, sqlTab, workspace } from './tess.mjs';

const axe = readFileSync(createRequire(import.meta.url).resolve('axe-core/axe.min.js'), 'utf8');
const ws = workspace();
demo(ws);
const browser = await chromium.launch();
let failed = 0;

for (const theme of ['light', 'dark']) {
	const srv = await ws.serve();
	const page = await browser.newPage({ viewport: { width: 1400, height: 900 }, colorScheme: theme });
	page.on('pageerror', (e) => {
		failed++;
		console.log(`FAIL ${theme} page error: ${e.message}`);
	});
	const audit = async (screen) => {
		await page.waitForTimeout(300); // transitions would show half-faded colours
		await page.evaluate(axe);
		const { violations, passes } = await page.evaluate(() =>
			window.axe.run(document, { runOnly: ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa'] })
		);
		if (!passes.some((p) => p.id === 'color-contrast')) {
			failed++;
			console.log(`FAIL ${theme} ${screen}: contrast was not checked`);
		}
		console.log(violations.length ? 'FAIL' : 'ok  ', theme, screen);
		for (const v of violations) {
			failed++;
			console.log(`     ${v.id} (${v.impact}): ${v.help}`);
			for (const n of v.nodes.slice(0, 4)) console.log(`       ${n.target.join(' ')}\n         ${n.failureSummary.split('\n').slice(1).join(' ').trim()}`);
			if (v.nodes.length > 4) console.log(`       and ${v.nodes.length - 4} more`);
		}
	};
	// A screen that cannot be reached is a failure, but must not hide the others.
	const screen = async (name, reach) => {
		try {
			await reach();
			await audit(name);
		} catch (e) {
			failed++;
			console.log(`FAIL ${theme} ${name}: ${e.message.split('\n')[0]}`);
		}
	};

	await screen('start page', async () => {
		await page.goto(srv.url);
		await page.getByTitle('Open a SQL tab on demo').waitFor();
	});
	await screen('database picker', async () => {
		await page.getByRole('button', { name: 'New connection' }).first().click();
		await page.getByRole('dialog').waitFor();
	});
	await screen('connection form', async () => {
		await page.getByRole('dialog').getByRole('button', { name: /PostgreSQL/ }).click();
		await page.getByLabel('Host', { exact: false }).first().waitFor();
		const more = page.getByRole('dialog').locator('summary');
		if (await more.count()) await more.first().click();
	});
	await screen('SQLite form', async () => {
		await page.keyboard.press('Escape');
		await page.getByRole('dialog').waitFor({ state: 'detached' });
		await page.getByRole('button', { name: 'New connection' }).first().click();
		await page.getByRole('dialog').getByRole('button', { name: /SQLite/ }).click();
		await page.getByLabel('Database file', { exact: false }).first().waitFor();
	});
	await screen('empty SQL tab', async () => {
		await page.keyboard.press('Escape');
		await page.getByRole('dialog').waitFor({ state: 'detached' });
		await page.getByTitle('Open a SQL tab on demo').first().click();
		await page.locator('.cm-content').waitFor();
	});
	await screen('result grid', async () => {
		await runSQL(page, "SELECT id, name, note, 1.5 AS n FROM customers -- comment\nWHERE name <> 'x' ORDER BY id");
		await page.getByRole('gridcell', { name: 'Ada' }).waitFor();
	});
	await screen('cell menu', async () => {
		await page.getByRole('gridcell', { name: 'Ada' }).click({ button: 'right' });
		await page.getByRole('menu').waitFor();
	});
	await screen('value viewer', async () => {
		await page.getByRole('menuitem', { name: 'View value' }).click();
		await page.getByRole('dialog').waitFor();
	});
	await screen('query error', async () => {
		await page.keyboard.press('Escape');
		await runSQL(page, 'SELECT * FROM missing');
		await page.locator('.error-box').first().waitFor();
	});
	await screen('write confirmation', async () => {
		await runSQL(page, 'DELETE FROM orders');
		await page.getByRole('dialog').waitFor();
	});
	await screen('browse', async () => {
		await page.keyboard.press('Escape');
		await page.getByRole('dialog').waitFor({ state: 'detached' });
		await openTable(page, 'customers');
		await page.getByRole('gridcell', { name: 'Alan' }).waitFor();
	});
	await screen('pending edit', async () => {
		await page.getByRole('gridcell', { name: 'Alan' }).dblclick();
		await page.locator('.grid textarea').fill('Alan T');
		await page.keyboard.press('Enter');
		await page.locator('.td.pending').waitFor();
	});
	await screen('close confirmation', async () => {
		await page.locator('.tab.on .close').click();
		await page.getByRole('dialog').waitFor();
	});
	await screen('table menu', async () => {
		await page.keyboard.press('Escape');
		await page.getByRole('dialog').waitFor({ state: 'detached' });
		await page.locator('button.label', { hasText: 'orders' }).first().click({ button: 'right' });
		await page.getByRole('menu').waitFor();
	});
	await screen('structure', async () => {
		await page.getByRole('menuitem', { name: /structure/i }).first().click();
		await page.getByRole('tablist', { name: 'Structure sections' }).waitFor();
	});
	await screen('theme chosen by hand', async () => {
		// The button cycles System, Light, Dark; stop on this pass's theme, chosen by hand this time.
		await page.keyboard.press('Escape');
		const button = page.getByRole('button', { name: /^Theme: / });
		for (const [now, next] of [['System', 'Light'], ['Light', 'Dark'], ['Dark', 'System']]) {
			const label = `Theme: ${now}. Switch to ${next}`;
			if ((await button.getAttribute('aria-label')) !== label) throw new Error(`theme button says ${await button.getAttribute('aria-label')}, want ${label}`);
			if ((await button.getAttribute('title')) !== label) throw new Error(`theme tooltip does not match ${label}`);
			if (now.toLowerCase() === theme) break;
			await button.click();
		}
		const got = await page.evaluate(() => [document.documentElement.dataset.theme, localStorage.getItem('tessera-theme')]);
		if (got[0] !== theme || got[1] !== theme) throw new Error(`after choosing ${theme}: data-theme ${got[0]}, stored ${got[1]}`);
		await page.reload();
		await button.waitFor();
		if ((await page.evaluate(() => document.documentElement.dataset.theme)) !== theme) throw new Error(`${theme} did not survive a reload`);
		await button.focus();
	});
	await page.close();
	await srv.stop();
}
await browser.close();
ws.remove();
process.exitCode = failed ? 1 : 0;
