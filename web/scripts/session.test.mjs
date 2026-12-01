import assert from 'node:assert/strict';
import test from 'node:test';
import { parseSaved } from '../src/lib/session.ts';

const tab = { profile: 'a', title: 'a · Query 1', sql: 'SELECT 1', manual: true };

test('reads back what was saved', () => {
	assert.deepEqual(parseSaved(JSON.stringify({ tabs: [tab], active: 0 }), ['a']), { tabs: [tab], active: 0 });
});

test('drops tabs of missing connections, and keeps the right one active', () => {
	const saved = { tabs: [{ ...tab, profile: 'gone' }, tab, { ...tab, sql: 'SELECT 2' }], active: 2 };
	const got = parseSaved(JSON.stringify(saved), ['a']);
	assert.deepEqual(got.tabs.map((t) => t.sql), ['SELECT 1', 'SELECT 2']);
	assert.equal(got.active, 1);
});

test('survives anything else in storage', () => {
	for (const text of [null, '', 'x', 'null', '[]', '1', '{"tabs":1}', '{"tabs":[null,1,{"profile":"a"}],"active":"0"}']) {
		assert.deepEqual(parseSaved(text, ['a']), { tabs: [], active: -1 });
	}
});
