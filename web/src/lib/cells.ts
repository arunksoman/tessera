// Cells and previews of cells. A large value arrives as its start, with its full size and
// usually a handle that fetches the rest. Pure functions, tested by scripts/cells.test.mjs.
import type { Cell, Cut } from './api.ts';

export function isCut(c: Cell | undefined): c is Cut {
	return typeof c === 'object' && c !== null && 'size' in c;
}

/** The text of a cell, or of its preview; bytes stay base64. */
export function cellSource(c: Cell): string {
	if (c === null) return '';
	if (typeof c === 'string') return c;
	return 'text' in c ? c.text : c.b64;
}

/** Whether a text editor can hold the value, once it is fetched whole. */
export function canEdit(c: Cell | undefined): boolean {
	if (c === null || typeof c === 'string') return true;
	return isCut(c) && 'text' in c && !!c.handle;
}

/** Text too long or too tall for a one-line editor in the grid. */
export function needsRoom(s: string): boolean {
	return s.length > 200 || s.includes('\n');
}

/**
 * A text box turns every line ending into \n. Gives an edited value back the endings the
 * original had, when it used only \r\n, so editing one line does not change the others.
 */
export function keepNewlines(original: string, edited: string): string {
	const crlf = original.split('\r\n').length - 1;
	const lf = original.split('\n').length - 1;
	return crlf > 0 && crlf === lf ? edited.replace(/\r?\n/g, '\r\n') : edited;
}

export function formatSize(n: number): string {
	if (n < 0) return 'unknown size';
	if (n < 1024) return `${n} bytes`;
	if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
	return `${(n / 1024 / 1024).toFixed(1)} MiB`;
}

/** Text for display only: never parsed as HTML. */
export function cellText(c: Cell, max = 300): string {
	if (c === null) return 'NULL';
	const more = typeof c === 'object' && 'size' in c ? '…' : '';
	if (typeof c === 'object' && 'b64' in c) {
		const bin = atob(c.b64);
		let hex = '\\x';
		for (let i = 0; i < Math.min(bin.length, max / 2); i++) hex += bin.charCodeAt(i).toString(16).padStart(2, '0');
		return bin.length > max / 2 ? hex + '…' : hex + more;
	}
	const t = typeof c === 'object' ? c.text : c;
	const s = t.length > max ? t.slice(0, max) + '…' : t + more;
	return s.replace(/\r?\n/g, '⏎').replace(/\t/g, '→');
}
