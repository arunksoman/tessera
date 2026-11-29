// What results count for in the page, so many tabs together stay bounded. The numbers match
// the server's in internal/engine/budget.go. Tested by scripts/memory.test.mjs.
import type { Cell } from './api.ts';

export const RESULT_ROWS = 50_000;
export const RESULT_BYTES = 64 * 2 ** 20;
export const HELD_BYTES = 256 * 2 ** 20;

/** What rows count for: their text, plus a fixed cost per cell. */
export function cost(rows: Cell[][]): number {
	let n = 0;
	for (const row of rows) {
		n += 32 * row.length;
		for (const c of row) if (c !== null) n += typeof c === 'string' ? c.length : c.b64.length;
	}
	return n;
}

const held = new Map<string, number>();

/** Records what a tab holds now; 0 releases it. */
export function hold(tab: string, bytes: number) {
	if (bytes > 0) held.set(tab, bytes);
	else held.delete(tab);
}

/** How many bytes a tab may hold, given the other tabs. Never below 1, so the server sees a limit. */
export function room(tab: string): number {
	let others = 0;
	for (const [id, n] of held) if (id !== tab) others += n;
	return Math.max(1, Math.min(RESULT_BYTES, HELD_BYTES - others));
}
