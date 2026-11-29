import assert from 'node:assert/strict';
import { test } from 'node:test';
import { canEdit, cellSource, cellText, formatSize, isCut, keepNewlines, needsRoom } from '../src/lib/cells.ts';
import { rowJSON, rowTSV } from '../src/lib/keys.ts';
import { cost } from '../src/lib/memory.ts';

const cut = { text: 'abc', size: 9, handle: 'h' };
const cutBytes = { b64: '/wA=', size: 9, handle: 'h' };

test('only previews are cut', () => {
	assert.equal(isCut(cut), true);
	assert.equal(isCut(cutBytes), true);
	for (const c of [null, undefined, '', 'x', { b64: 'AA==' }]) assert.equal(isCut(c), false);
});

test('previews show, count, and copy as their text', () => {
	assert.equal(cellText(cut), 'abc…');
	assert.equal(cellText(cutBytes), '\\xff00…');
	assert.equal(cellText({ b64: '/wA=' }), '\\xff00');
	assert.equal(cellSource(cut), 'abc');
	assert.equal(cellSource(cutBytes), '/wA=');
	assert.equal(cost([[cut, cutBytes]]), 64 + 3 + 4);
	assert.equal(rowTSV([cut, 'x']), 'abc\tx');
	assert.equal(rowJSON(['a', 'b'], ['x', { b64: 'AA==' }]), '{"a":"x","b":{"b64":"AA=="}}');
});

test('a preview is editable only as text with a handle', () => {
	assert.equal(canEdit(cut), true);
	assert.equal(canEdit(null), true);
	assert.equal(canEdit('x'), true);
	assert.equal(canEdit(cutBytes), false);
	assert.equal(canEdit({ text: 'abc', size: 9 }), false);
	assert.equal(canEdit({ b64: 'AA==' }), false);
	assert.equal(canEdit(undefined), false);
});

test('line endings survive a text box', () => {
	assert.equal(keepNewlines('a\r\nb', 'a\nc\nd'), 'a\r\nc\r\nd');
	assert.equal(keepNewlines('a\nb', 'a\nc'), 'a\nc');
	assert.equal(keepNewlines('a\r\nb\nc', 'a\nb\nc'), 'a\nb\nc'); // mixed endings cannot be restored
	assert.equal(keepNewlines('', 'a\nb'), 'a\nb');
	assert.equal(keepNewlines('a\r\nb', 'a\r\nb'), 'a\r\nb');
});

test('long or tall text gets a larger editor', () => {
	assert.equal(needsRoom('short'), false);
	assert.equal(needsRoom('two\nlines'), true);
	assert.equal(needsRoom('x'.repeat(201)), true);
});

test('sizes', () => {
	assert.deepEqual([-1, 12, 2048, 3 * 1024 * 1024].map(formatSize), ['unknown size', '12 bytes', '2.0 KiB', '3.0 MiB']);
});
