import assert from 'node:assert/strict';
import { test } from 'node:test';
import { cost, HELD_BYTES, hold, RESULT_BYTES, room } from '../src/lib/memory.ts';

test('NULLs and empty cells are not free', () => {
	assert.equal(cost([['ab', null, { b64: '/wA=' }], ['', null, null]]), 6 * 32 + 2 + 4);
	assert.equal(cost([]), 0);
});

test('tabs share one limit', () => {
	assert.equal(room('a'), RESULT_BYTES);
	hold('a', RESULT_BYTES);
	assert.equal(room('a'), RESULT_BYTES, 'a tab may replace its own result');
	hold('b', HELD_BYTES - RESULT_BYTES);
	assert.equal(room('c'), 1);
	hold('b', HELD_BYTES - RESULT_BYTES - 10);
	assert.equal(room('c'), 10);
	hold('a', 0);
	hold('b', 0);
	assert.equal(room('c'), RESULT_BYTES);
});
