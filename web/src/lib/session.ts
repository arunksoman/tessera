// What a page keeps across a reload, in this browser tab's own storage: the text of its SQL tabs.
// Pure functions, tested by scripts/session.test.mjs.

export type SavedTab = { profile: string; title: string; sql: string; manual?: boolean };
export type Saved = { tabs: SavedTab[]; active: number };

/** Reads what was saved, dropping anything malformed and tabs of connections that are gone. */
export function parseSaved(text: string | null, profiles: string[]): Saved {
	let raw: { tabs?: unknown; active?: unknown };
	try {
		raw = JSON.parse(text ?? '{}') ?? {};
	} catch {
		raw = {};
	}
	const tabs: SavedTab[] = [];
	let active = -1;
	(Array.isArray(raw.tabs) ? raw.tabs : []).forEach((t: Partial<SavedTab> | null, i) => {
		if (typeof t?.profile !== 'string' || typeof t.title !== 'string' || typeof t.sql !== 'string' || !profiles.includes(t.profile)) return;
		if (i === raw.active) active = tabs.length;
		tabs.push({ profile: t.profile, title: t.title, sql: t.sql, ...(t.manual === true ? { manual: true } : {}) });
	});
	return { tabs, active };
}
