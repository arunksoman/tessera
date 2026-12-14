// Client for tess serve's /api. Values stay strings, so integers and decimals never pass
// through a JavaScript number; bytes that are not UTF-8 arrive as {b64}.

export type Cell = string | null | { b64: string } | Cut;
/** The start of a large value. handle fetches the whole; without one it cannot be fetched. */
export type Cut = ({ text: string } | { b64: string }) & { size: number; handle?: string };
/** generated marks a column the database computes, which cannot be edited. */
export type Field = { name: string; type?: string; kind: string; generated?: boolean };
export type Segment = { kind: string; name: string };
export type Ref = Segment[];

export type FormField = {
	name: string;
	label: string;
	type: 'text' | 'int' | 'bool' | 'enum' | 'secret' | 'file' | string;
	required?: boolean;
	options?: string[];
	default?: string;
};
export type FileEntry = { name: string; dir?: boolean; size?: number };
export type Files = {
	path: string;
	kind: 'dir' | 'file' | 'missing';
	parent?: string;
	parentExists?: boolean;
	size?: number;
	entries?: FileEntry[];
	truncated?: boolean;
	denied?: string;
	home: string;
	roots: string[];
	sep: string;
};
export type Tile = {
	id: string;
	name: string;
	style: { color?: string; glyph?: string };
	form: FormField[];
	/** A plugin's own version and how settled it is; built-in tiles have neither. */
	version?: string;
	stability?: 'alpha' | 'beta' | 'stable';
	/** Settings that can change while a saved secret is kept; any other asks for it again. */
	sameServer?: string[];
};

export type Profile = {
	name: string;
	tile: string;
	env?: string;
	/** A palette name chosen in the web app; see colors in connections.ts. */
	color?: string;
	readOnly: boolean;
	noHistory: boolean;
	values: Record<string, string>;
	secrets: Record<string, boolean>;
	warnings?: string[];
};
export type SaveProfile = {
	from?: string;
	tile: string;
	env: string;
	color: string;
	readOnly: boolean;
	noHistory: boolean;
	values: Record<string, string>;
	secrets: Record<string, string>;
};
export type Saved = Profile & { connected: boolean; error?: string };

/** detail is a short note shown beside the label, such as a parameter's type. */
export type TreeNode = { ref: Ref; kind: string; label: string; hasChildren: boolean; browsable: boolean; detail?: string };
/** fields hold the values of targetFields in one record of target, in order. */
export type ForeignKey = { name: string; fields: string[]; target: Ref; targetFields: string[] };
export type Keys = { primary: string[]; foreign: ForeignKey[] };
export type Shape = 'table' | 'document' | 'tree' | 'keyvalue' | 'scalar';
export type Layout = { fields: Field[]; key: string[]; note?: string; estimate: number; shape: Shape };
export type Filter = { field: string; op: string; value: Cell };
export type BrowseRequest = {
	ref: Ref;
	sort?: { field: string; desc: boolean }[];
	filter?: Filter[];
	after?: Cell[];
	offset?: number;
	cursor?: string;
	limit?: number;
};
// more says whether another page may follow; cursor, when set, is sent back to get it.
export type BrowseResult = { layout: Layout; fields: Field[]; rows: Cell[][]; more: boolean; cursor?: string };

export type Prompt = { statement: string; verb: string; reason: string; risk: string; env?: string };
export type ExecEvent =
	| { t: 'schema'; stmt: number; fields: Field[] }
	| { t: 'rows'; stmt: number; rows: Cell[][] }
	| { t: 'done'; stmt: number; affected?: number; hasAffected?: boolean; tag?: string }
	/** finishing: the statement still runs to its end, with its remaining rows discarded. */
	| { t: 'truncated'; stmt: number; affected?: number; finishing?: boolean }
	| { t: 'error'; stmt: number; error: string }
	/** stale: the run used the connection's settings from before they changed, as the tab holds a transaction. */
	| { t: 'end'; inTx?: boolean; ddl?: boolean; stale?: boolean };

export type Change = { key: Cell[]; old: Record<string, Cell>; set: Record<string, Cell> };
/** risk and reason are the safety gate's view of a step: none, write, or destructive. */
export type PlanStep = { preview: string; expectRows: number; risk: string; reason?: string };
export type Plan = { id: string; steps: PlanStep[]; atomic: boolean };

// Structure of a table or view. Type, default, and trigger texts are in the database's own SQL.
export type FieldDef = {
	name: string;
	type: string;
	nullable: boolean;
	default: string;
	comment: string;
	primary: boolean;
	collation: string;
	extra: string;
};
export type IndexDef = {
	name: string;
	fields: string[];
	unique: boolean;
	primary: boolean;
	constraint: boolean;
	method: string;
	definition: string;
};
export type RelationDef = {
	name: string;
	fields: string[];
	target: Ref;
	targetFields: string[];
	onUpdate: string;
	onDelete: string;
};
export type TriggerDef = {
	name: string;
	timing: string;
	events: string[];
	forEach: string;
	condition: string;
	action: string;
	definition: string;
};
export type Structure = {
	fields: FieldDef[];
	indexes: IndexDef[];
	relations: RelationDef[];
	triggers: TriggerDef[];
	/** The ON UPDATE and ON DELETE actions the server accepts. */
	actions: string[];
};
export type StructureChange = {
	op: string;
	name?: string;
	field?: FieldDef;
	from?: FieldDef;
	index?: IndexDef;
	relation?: RelationDef;
	trigger?: TriggerDef;
};
export type ExportFormat = 'csv' | 'json' | 'jsonl' | 'sql';
export type ImportFormat = 'csv' | 'json' | 'jsonl';
const importTypes: Record<ImportFormat, string> = { csv: 'text/csv', json: 'application/json', jsonl: 'application/x-ndjson' };

export class ApiError extends Error {
	constructor(
		readonly status: number,
		message: string,
		readonly code = '',
		readonly prompts: Prompt[] = []
	) {
		super(message);
	}
}

/** Called when the session is gone, so the app can say how to sign in again. */
export let onSignedOut = () => {};
export function setSignedOutHandler(f: () => void) {
	onSignedOut = f;
}

async function fail(res: Response): Promise<never> {
	let body: { error?: string; code?: string; prompts?: Prompt[] } = {};
	try {
		body = await res.json();
	} catch {
		// not JSON
	}
	if (res.status === 401) onSignedOut();
	throw new ApiError(res.status, body.error || res.statusText, body.code, body.prompts);
}

async function call<T>(method: string, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
	const res = await fetch(path, {
		method,
		headers: body === undefined ? {} : { 'Content-Type': 'application/json' },
		body: body === undefined ? undefined : JSON.stringify(body),
		signal,
		credentials: 'same-origin'
	});
	if (!res.ok) return fail(res);
	if (res.status === 204) return undefined as T;
	return res.json();
}

const conn = (profile: string) => `/api/conns/${encodeURIComponent(profile)}`;

export const api = {
	version: () => call<{ version: string }>('GET', '/api/version'),
	tiles: () => call<Tile[]>('GET', '/api/tiles'),
	profiles: () => call<Profile[]>('GET', '/api/profiles'),
	saveProfile: (name: string, p: SaveProfile) => call<Saved>('PUT', `/api/profiles/${encodeURIComponent(name)}`, p),
	deleteProfile: (name: string) => call<void>('DELETE', `/api/profiles/${encodeURIComponent(name)}`),
	tree: (profile: string, ref: Ref, cursor = '') =>
		call<{ nodes: TreeNode[]; next: string }>('POST', `${conn(profile)}/tree`, { ref, cursor }),
	keys: (profile: string, ref: Ref) => call<Keys>('POST', `${conn(profile)}/keys`, { ref }),
	browse: (profile: string, req: BrowseRequest, signal?: AbortSignal) =>
		call<BrowseResult>('POST', `${conn(profile)}/browse`, req, signal),
	/** The whole of a value a preview came from, or a longer preview of a very large one. */
	value: (profile: string, handle: string) => call<{ value: Cell }>('POST', `${conn(profile)}/value`, { handle }),
	/** A download link for the whole of a value, however large. */
	valueURL: (profile: string, handle: string, name: string) => `${conn(profile)}/value?${new URLSearchParams({ handle, name })}`,
	plan: (profile: string, ref: Ref, changes: Change[]) => call<Plan>('POST', `${conn(profile)}/plan`, { ref, changes }),
	apply: (profile: string, id: string, confirm: boolean) =>
		call<void>('POST', `${conn(profile)}/apply`, { id, confirm }),
	structure: (profile: string, ref: Ref) => call<Structure>('POST', `${conn(profile)}/structure`, { ref }),
	planStructure: (profile: string, ref: Ref, changes: StructureChange[]) =>
		call<Plan>('POST', `${conn(profile)}/structure/plan`, { ref, changes }),
	/** Lists a folder, or says whether a path is a file or missing. Only a local tess serve answers. */
	files: (path: string) => call<Files>('GET', `/api/files?path=${encodeURIComponent(path)}`),
	createScript: (profile: string, ref: Ref) => call<{ script: string }>('POST', `${conn(profile)}/script`, { ref }),
	/** A download link: the browser saves the file in the background, streaming from the server. */
	exportURL(profile: string, ref: Ref, format: ExportFormat, neutralize = true): string {
		const q = new URLSearchParams({ ref: JSON.stringify(ref), format });
		if (!neutralize) q.set('neutralize', '0');
		return `${conn(profile)}/export?${q}`;
	},
	/** A one-time download link that runs a statement again and streams every row. It must only read. */
	async statementExportURL(profile: string, sql: string, stmt: number, format: ExportFormat, name: string, neutralize = true): Promise<string> {
		const { id } = await call<{ id: string }>('POST', `${conn(profile)}/export`, { sql, stmt, format, name, neutralize });
		return `${conn(profile)}/export/${id}`;
	},
	/** Uploads a file as it is; the server streams it into the table in one transaction where it can. */
	importFile(
		profile: string,
		ref: Ref,
		file: Blob,
		format: ImportFormat,
		opts: { emptyNull: boolean; confirm: boolean },
		signal?: AbortSignal
	): Promise<{ rows: number; skipped?: string[] }> {
		const q = new URLSearchParams({ ref: JSON.stringify(ref) });
		if (!opts.emptyNull) q.set('emptyNull', '0');
		if (opts.confirm) q.set('confirm', '1');
		return fetch(`${conn(profile)}/import?${q}`, {
			method: 'POST',
			headers: { 'Content-Type': importTypes[format] },
			body: file,
			signal,
			credentials: 'same-origin'
		}).then((res) => (res.ok ? res.json() : fail(res)));
	},
	/** Whether the tab has a transaction open, once a script that was cancelled has stopped. */
	tabState: (profile: string, tab: string) => call<{ inTx: boolean }>('GET', `${conn(profile)}/tabs/${encodeURIComponent(tab)}`),
	/** Ends the tab's session, which rolls back an open transaction. Also sent as the page goes away. */
	closeTab: (profile: string, tab: string) =>
		fetch(`${conn(profile)}/tabs/${encodeURIComponent(tab)}`, { method: 'DELETE', credentials: 'same-origin', keepalive: true }).catch(() => {}),

	/**
	 * Streams a script's results. Aborting the signal cancels the statement on the server. With
	 * begin, the server first runs it if the tab has no transaction open.
	 */
	async exec(
		profile: string,
		tab: string,
		sql: string,
		opts: { confirm?: string[]; budget: number; begin?: string },
		onEvent: (e: ExecEvent) => void,
		signal: AbortSignal
	): Promise<void> {
		const res = await fetch(`${conn(profile)}/exec`, {
			method: 'POST',
			headers: { 'Content-Type': 'application/json' },
			body: JSON.stringify({ tab, sql, ...opts }),
			signal,
			credentials: 'same-origin'
		});
		if (!res.ok) return fail(res);
		const reader = res.body!.pipeThrough(new TextDecoderStream()).getReader();
		let buf = '';
		for (;;) {
			const { value, done } = await reader.read();
			if (done) break;
			buf += value;
			let nl: number;
			while ((nl = buf.indexOf('\n')) >= 0) {
				const line = buf.slice(0, nl);
				buf = buf.slice(nl + 1);
				if (line) onEvent(JSON.parse(line));
			}
		}
	}
};

export function randomId(): string {
	const b = new Uint8Array(9);
	crypto.getRandomValues(b);
	return btoa(String.fromCharCode(...b)).replace(/[+/=]/g, '');
}
