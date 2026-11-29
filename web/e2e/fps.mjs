// Measures the app's grid while it scrolls 50,000 rows of 20 columns in Chromium, Firefox, and
// WebKit, against the 55 FPS target. Fails on a blank frame, or on a frame rate under the floor.
//
// The target is for real hardware. A machine with no GPU paints in software, so FPS_FLOOR sets
// what to enforce there, as a share of the target. FPS_FLOOR_WEBKIT is the same for WebKit, whose
// software painting is far slower.
//
// Usage, from the repository root after `make` and `npm ci` in web/e2e:
//   node web/e2e/fps.mjs [./tess]        HEADED=1 for visible windows, kept in the foreground
import { appendFileSync } from 'node:fs';
import * as pw from 'playwright';
import { demo, runSQL, sqlTab, workspace } from './tess.mjs';

const TARGET = 55;
const FLOOR = Number(process.env.FPS_FLOOR ?? 0.9);
const WEBKIT_FLOOR = Number(process.env.FPS_FLOOR_WEBKIT ?? FLOOR);

// Times whole frames over a scroll pattern. A blank check costs a little in 2 frames of 30.
const SCROLL = async ({ pattern, frames }) => {
	const v = document.querySelector('.grid');
	const maxTop = v.scrollHeight - v.clientHeight;
	v.scrollTop = 0;
	await new Promise((r) => setTimeout(r, 200));
	const blank = () => {
		const box = v.getBoundingClientRect();
		const el = document.elementFromPoint(box.left + 200, box.top + box.height / 2);
		return !el?.closest('.tr');
	};
	const times = [];
	let blanks = 0;
	let wasBlank = false;
	let last = performance.now();
	await new Promise((done) => {
		let i = 0;
		const tick = () => {
			const now = performance.now();
			if (i > 0) times.push(now - last);
			last = now;
			// One empty frame can be a scroll event still on its way; two in a row are seen.
			if (i % 30 === 15) wasBlank = blank();
			if (i % 30 === 16 && wasBlank && blank()) blanks++;
			if (i++ >= frames) return done();
			if (pattern === 'wheel') v.scrollTop += 120;
			if (pattern === 'drag') v.scrollTop = (i / frames) * maxTop;
			if (pattern === 'jump') v.scrollTop = Math.random() * maxTop;
			requestAnimationFrame(tick);
		};
		requestAnimationFrame(tick);
	});
	times.sort((a, b) => a - b);
	return {
		fps: Math.round((1000 * times.length) / times.reduce((a, b) => a + b, 0)),
		p95: Math.round(times[Math.floor(times.length * 0.95)]),
		max: Math.round(times.at(-1)),
		blanks
	};
};

const ws = workspace();
demo(ws);
const columns = Array.from({ length: 18 }, (_, i) => `'value ' || (n * ${i + 3}) AS c${i}`).join(', ');
const sql = `WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM g WHERE n < 50000) SELECT n, n * 0.5 AS half, ${columns} FROM g`;

const out = ['| Browser | Pattern | FPS | p95 ms | max ms | blank frames | 55 FPS |', '|---|---|---|---|---|---|---|'];
let failed = false;
for (const name of (process.env.BROWSERS ?? 'chromium,firefox,webkit').split(',')) {
	const srv = await ws.serve();
	const browser = await pw[name].launch({ headless: !process.env.HEADED });
	const page = await browser.newPage({ viewport: { width: 1600, height: 900 } });
	await sqlTab(page, srv.url);
	await runSQL(page, sql);
	await page.waitForFunction(() => document.querySelector('.grid')?.getAttribute('aria-rowcount') === '50001', null, { timeout: 60000 });
	let idle;
	for (const pattern of ['idle', 'wheel', 'drag', 'jump']) {
		const r = await page.evaluate(SCROLL, { pattern, frames: 240 });
		idle ??= r.fps;
		// Drag and jump replace every cell on every frame, which no target covers.
		const gated = pattern === 'wheel';
		const ok = r.blanks === 0 && (!gated || r.fps >= Math.min(TARGET, idle) * (name === 'webkit' ? WEBKIT_FLOOR : FLOOR));
		failed ||= !ok;
		const row = `| ${name} ${browser.version()} | ${pattern} | ${r.fps} | ${r.p95} | ${r.max} | ${r.blanks} | ${r.fps >= TARGET ? 'yes' : 'no'}${ok ? '' : ' **FAIL**'} |`;
		out.push(row);
		console.log(row);
	}
	await browser.close();
	await srv.stop();
}
ws.remove();
if (process.env.GITHUB_STEP_SUMMARY) appendFileSync(process.env.GITHUB_STEP_SUMMARY, `## Grid frame rate\n\n${out.join('\n')}\n`);
process.exitCode = failed ? 1 : 0;
