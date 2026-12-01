import { api, randomId, type Filter, type Profile, type Ref, type Tile } from './api';
import { browseTitle } from './keys.ts';
import { parseSaved } from './session.ts';
import { parseRecent, renameRecent, touchRecent, type Recent } from './connections.ts';

export type Tab =
	// manual opens a transaction before a run when none is open, so nothing commits by itself.
	| { id: string; kind: 'sql'; profile: string; title: string; sql: string; manual?: boolean }
	// filter is what the tab opened with, such as the key of a referenced row.
	| { id: string; kind: 'browse'; profile: string; title: string; ref: Ref; filter?: Filter[] }
	| { id: string; kind: 'structure'; profile: string; title: string; ref: Ref };

/** A dialog acting on one object from the tree's menu. */
export type ObjectDialog = {
	kind: 'export' | 'import' | 'rename' | 'truncate' | 'drop';
	profile: string;
	ref: Ref;
};

/** Work that runs on while the user does other things, shown in the footer. */
export type Job = { id: string; label: string; cancel: () => void };

export type Theme = 'system' | 'light' | 'dark';

class AppState {
	tiles = $state<Tile[]>([]);
	/** The tess build serving this page. */
	version = $state('');
	profiles = $state<Profile[]>([]);
	tabs = $state<Tab[]>([]);
	active = $state<string | null>(null);
	signedOut = $state(false);
	loadError = $state('');
	/** Bumped after DDL, so open trees reload. */
	treeVersion = $state<Record<string, number>>({});
	theme = $state<Theme>(readTheme());
	toast = $state<{ text: string; kind: 'ok' | 'error' } | null>(null);
	/** Connections used most recently, newest first, kept in this browser only. */
	recent = $state<Recent[]>(readRecent());
	/** Connections expanded in the sidebar tree. */
	expanded = $state<Record<string, boolean>>({});
	dialog = $state<ObjectDialog | null>(null);
	jobs = $state<Job[]>([]);
	/** What closing each tab would lose, by tab id. */
	risks = $state<Record<string, string>>({});
	/** The tab waiting for the user to confirm closing it. */
	closing = $state<Tab | null>(null);
	private toastTimer: ReturnType<typeof setTimeout> | undefined;

	activeTab = $derived(this.tabs.find((t) => t.id === this.active) ?? null);

	async load() {
		try {
			const [tiles, profiles, v] = await Promise.all([api.tiles(), api.profiles(), api.version()]);
			this.tiles = tiles;
			this.profiles = profiles;
			this.version = v.version;
			this.loadError = '';
		} catch (e) {
			this.loadError = (e as Error).message;
		}
	}

	async reloadProfiles() {
		this.profiles = await api.profiles();
	}

	tile(id: string) {
		return this.tiles.find((t) => t.id === id);
	}

	profile(name: string) {
		return this.profiles.find((p) => p.name === name);
	}

	/** Opens a connection from the start page: a SQL tab, with its tree expanded. */
	connect(profile: string) {
		this.expanded[profile] = true;
		this.openSQL(profile);
	}

	openSQL(profile: string, sql = '') {
		this.used(profile);
		const n = this.tabs.filter((t) => t.kind === 'sql' && t.profile === profile).length + 1;
		const tab: Tab = { id: randomId(), kind: 'sql', profile, title: `${profile} · Query ${n}`, sql };
		this.tabs.push(tab);
		this.active = tab.id;
	}

	/** Opens a browse tab, or switches to the one already showing ref with the same filter. */
	openBrowse(profile: string, ref: Ref, filter: Filter[] = []) {
		this.used(profile);
		const key = JSON.stringify([ref, filter]);
		const open = this.tabs.find((t) => t.kind === 'browse' && t.profile === profile && JSON.stringify([t.ref, t.filter ?? []]) === key);
		if (open) {
			this.active = open.id;
			return;
		}
		const tab: Tab = { id: randomId(), kind: 'browse', profile, title: browseTitle(ref, filter) || profile, ref, filter };
		this.tabs.push(tab);
		this.active = tab.id;
	}

	/** Opens an object's structure, or switches to the tab already showing it. */
	openStructure(profile: string, ref: Ref) {
		this.used(profile);
		const key = JSON.stringify(ref);
		const open = this.tabs.find((t) => t.kind === 'structure' && t.profile === profile && JSON.stringify(t.ref) === key);
		if (open) {
			this.active = open.id;
			return;
		}
		const tab: Tab = { id: randomId(), kind: 'structure', profile, title: ref[ref.length - 1]?.name ?? profile, ref };
		this.tabs.push(tab);
		this.active = tab.id;
	}

	/** Runs work in the background, listed in the footer until it ends. */
	async runJob<T>(label: string, work: (signal: AbortSignal) => Promise<T>): Promise<T> {
		const ctl = new AbortController();
		const job: Job = { id: randomId(), label, cancel: () => ctl.abort() };
		this.jobs.push(job);
		try {
			return await work(ctl.signal);
		} finally {
			this.jobs = this.jobs.filter((j) => j.id !== job.id);
		}
	}

	/** Says what closing a tab would lose, or nothing. */
	setRisk(id: string, risk: string) {
		if (risk) this.risks[id] = risk;
		else delete this.risks[id];
	}

	/** Whether closing this page, or only a connection's tabs, would lose work. */
	risky(profile?: string) {
		return this.tabs.some((t) => (profile === undefined || t.profile === profile) && this.risks[t.id]);
	}

	/** Closes a tab, asking first if that would lose work. */
	askClose(id: string) {
		if (this.risks[id]) this.closing = this.tabs.find((t) => t.id === id) ?? null;
		else this.closeTab(id);
	}

	/** Keeps the text of the SQL tabs for a reload of this page. */
	saveTabs(saved: string) {
		try {
			sessionStorage.setItem(tabsKey, saved);
		} catch {
			// storage blocked or full: a reload starts empty
		}
	}

	snapshot() {
		const sql = this.tabs.filter((t) => t.kind === 'sql');
		return JSON.stringify({
			tabs: sql.map(({ profile, title, sql, manual }) => ({ profile, title, sql, manual })),
			active: sql.findIndex((t) => t.id === this.active)
		});
	}

	/** Opens the SQL tabs saved before a reload, as new tabs: their sessions ended with the page. */
	restoreTabs() {
		let text: string | null = null;
		try {
			text = sessionStorage.getItem(tabsKey);
		} catch {
			return;
		}
		const saved = parseSaved(text, this.profiles.map((p) => p.name));
		const tabs = saved.tabs.map((t): Tab => ({ id: randomId(), kind: 'sql', ...t }));
		this.tabs.push(...tabs);
		this.active = (tabs[saved.active] ?? tabs[0])?.id ?? null;
	}

	/** Ends every SQL session, as this page goes away. */
	leave() {
		for (const t of this.tabs) if (t.kind === 'sql') api.closeTab(t.profile, t.id);
	}

	closeTab(id: string) {
		const i = this.tabs.findIndex((t) => t.id === id);
		if (i < 0) return;
		const [tab] = this.tabs.splice(i, 1);
		delete this.risks[id];
		if (tab.kind === 'sql') api.closeTab(tab.profile, tab.id);
		if (this.active === id) this.active = this.tabs[Math.min(i, this.tabs.length - 1)]?.id ?? null;
	}

	closeProfileTabs(profile: string) {
		for (const t of this.tabs.filter((t) => t.profile === profile)) this.closeTab(t.id);
	}

	cycleTab(step: number) {
		if (!this.tabs.length) return;
		const i = this.tabs.findIndex((t) => t.id === this.active);
		this.active = this.tabs[(i + step + this.tabs.length) % this.tabs.length].id;
	}

	/** Records a connection as used now. */
	used(profile: string) {
		this.saveRecent(touchRecent(this.recent, profile, Date.now()));
	}

	renamed(from: string, to: string) {
		this.saveRecent(renameRecent(this.recent, from, to));
		if (this.expanded[from]) this.expanded[to] = true;
		delete this.expanded[from];
	}

	forget(profile: string) {
		this.saveRecent(this.recent.filter((r) => r.name !== profile));
		delete this.expanded[profile];
	}

	private saveRecent(list: Recent[]) {
		this.recent = list;
		try {
			localStorage.setItem(recentKey, JSON.stringify(list));
		} catch {
			// storage blocked: the list lasts for this page only
		}
	}

	refreshTree(profile: string) {
		this.treeVersion[profile] = (this.treeVersion[profile] ?? 0) + 1;
	}

	setTheme(t: Theme) {
		this.theme = t;
		try {
			if (t === 'system') localStorage.removeItem('tessera-theme');
			else localStorage.setItem('tessera-theme', t);
		} catch {
			// storage blocked: the choice lasts for this page only
		}
		if (t === 'system') delete document.documentElement.dataset.theme;
		else document.documentElement.dataset.theme = t;
	}

	notify(text: string, kind: 'ok' | 'error' = 'ok') {
		this.toast = { text, kind };
		clearTimeout(this.toastTimer);
		this.toastTimer = setTimeout(() => (this.toast = null), kind === 'error' ? 6000 : 3000);
	}
}

const tabsKey = 'tessera-tabs';
const recentKey = 'tessera-recent';

function readRecent(): Recent[] {
	try {
		return parseRecent(localStorage.getItem(recentKey));
	} catch {
		return [];
	}
}

function readTheme(): Theme {
	try {
		const t = localStorage.getItem('tessera-theme');
		if (t === 'light' || t === 'dark') return t;
	} catch {
		// ignore
	}
	return 'system';
}

export const app = new AppState();
