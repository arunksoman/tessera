// Run with: npm test
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { nextTheme, themeLabel } from '../src/lib/theme.ts';

test('the theme button cycles System, Light, Dark', () => {
	assert.equal(nextTheme('system'), 'light');
	assert.equal(nextTheme('light'), 'dark');
	assert.equal(nextTheme('dark'), 'system');
});

test('the label names the current and the next theme', () => {
	assert.equal(themeLabel('system'), 'Theme: System. Switch to Light');
	assert.equal(themeLabel('dark'), 'Theme: Dark. Switch to System');
});
