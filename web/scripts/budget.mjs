// Fails if the built web app's JavaScript, gzipped, is over its budget, which is a
// little above what it is now. design.md section 8 allows 250 KiB initial.
// Initial is what the browser loads before any screen opens: the page's own files and everything
// they import. Run `npm run build` first.
import { readFileSync, readdirSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { gzipSync } from 'node:zlib';

export const BUDGET = { initial: 60 * 1024, total: 320 * 1024 };

export function measure(dir) {
	const size = (f) => gzipSync(readFileSync(path.join(dir, f)), { level: 9 }).length;
	const html = readFileSync(path.join(dir, 'index.html'), 'utf8');
	const initial = new Map();
	const todo = [...html.matchAll(/["'(]\/?(?:\.\/)?(_app\/[^"')]+\.js)["')]/g)].map((m) => m[1]);
	if (!todo.length) throw new Error('index.html loads no scripts');
	while (todo.length) {
		const f = todo.pop();
		if (initial.has(f)) continue;
		initial.set(f, size(f));
		// Static imports only: import(...) loads later, on demand.
		for (const m of readFileSync(path.join(dir, f), 'utf8').matchAll(/(?:\bfrom|\bimport)\s*["'](\.{1,2}\/[^"']+\.js)["']/g))
			todo.push(path.posix.join(path.posix.dirname(f), m[1]));
	}
	const sum = (xs) => [...xs].reduce((a, b) => a + b, 0);
	const all = readdirSync(dir, { recursive: true }).filter((f) => f.endsWith('.js'));
	return { initial: sum(initial.values()), total: sum(all.map(size)), files: initial.size };
}

export function check(got, budget = BUDGET) {
	return Object.keys(budget).filter((k) => got[k] > budget[k]);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
	const got = measure(path.join(path.dirname(fileURLToPath(import.meta.url)), '../build/app'));
	const over = check(got);
	for (const k of Object.keys(BUDGET)) {
		const kb = (n) => (n / 1024).toFixed(1);
		console.log(`${k}: ${kb(got[k])} KiB gzipped of ${kb(BUDGET[k])}${over.includes(k) ? '  OVER BUDGET' : ''}`);
	}
	process.exitCode = over.length ? 1 : 0;
}
