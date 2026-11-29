import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { check, measure } from './budget.mjs';

test('initial follows static imports and leaves out lazy ones', (t) => {
	const dir = mkdtempSync(path.join(tmpdir(), 'budget-'));
	t.after(() => rmSync(dir, { recursive: true }));
	mkdirSync(path.join(dir, '_app/chunks'), { recursive: true });
	const bulk = (n) => `//${randomBytes(n).toString('hex')}\n`; // about n bytes gzipped
	writeFileSync(path.join(dir, 'index.html'), '<link href="/_app/start.js" rel="modulepreload"><script>import("/_app/app.js")</script>');
	writeFileSync(path.join(dir, '_app/start.js'), 'import{a}from"./chunks/a.js";const l=()=>import("./chunks/lazy.js");');
	writeFileSync(path.join(dir, '_app/app.js'), 'import"./chunks/a.js"');
	writeFileSync(path.join(dir, '_app/chunks/a.js'), bulk(1000));
	writeFileSync(path.join(dir, '_app/chunks/lazy.js'), bulk(50_000));
	const got = measure(dir);
	assert.equal(got.files, 3);
	assert.ok(got.initial > 1000 && got.initial < 5000, `initial ${got.initial}`);
	assert.ok(got.total > 50_000, `total ${got.total}`);
	assert.deepEqual(check(got, { initial: 10_000, total: 10_000 }), ['total']);
	assert.deepEqual(check(got, { initial: 500, total: 100_000 }), ['initial']);
	assert.deepEqual(check(got, { initial: 10_000, total: 100_000 }), []);
});
