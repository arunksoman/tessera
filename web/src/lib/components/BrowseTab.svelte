<script lang="ts">
	import { api, ApiError, type Cell, type Change, type Field, type Filter, type Keys, type Layout, type Plan } from '#lib/api.ts';
	import { canEdit, cellText, isCut } from '#lib/cells.ts';
	import { columnMarks, followFilters, withLayoutTypes } from '#lib/keys.ts';
	import { cost, hold, RESULT_ROWS, room } from '#lib/memory.ts';
	import type { MenuItem } from '#lib/menu.ts';
	import { onDestroy, untrack } from 'svelte';
	import { app, type Tab } from '#lib/state.svelte.ts';
	import Confirm from './Confirm.svelte';
	import Grid from './Grid.svelte';

	let { tab }: { tab: Extract<Tab, { kind: 'browse' }> } = $props();

	const PAGE = 200;
	const ops = [
		{ op: '~', label: 'contains' },
		{ op: '=', label: '=' },
		{ op: '!=', label: '≠' },
		{ op: '<', label: '<' },
		{ op: '<=', label: '≤' },
		{ op: '>', label: '>' },
		{ op: '>=', label: '≥' },
		{ op: 'null', label: 'is null' },
		{ op: '!null', label: 'is not null' }
	];

	let layout = $state<Layout | null>(null);
	let fields = $state<Field[]>([]);
	// A plain array plus a version counter keeps big pages out of deep reactivity.
	const rows: Cell[][] = [];
	let version = $state(0);
	let loading = $state(false);
	let done = $state(false);
	let error = $state('');
	let sort = $state<{ field: string; desc: boolean } | null>(null);
	// A tab opened from a foreign key starts filtered to the referenced row.
	let filters = $state<Filter[]>(untrack(() => (tab.filter ?? []).map((f) => ({ ...f }))));
	let keys = $state<Keys | null>(null);
	let draft = $state<{ field: string; op: string; value: string }>({ field: '', op: '~', value: '' });
	let pending = new Map<string, Cell>();
	let pendingVersion = $state(0);
	let plan = $state<Plan | null>(null);
	let applying = $state(false);
	let applyError = $state('');
	let request = 0;
	// Set when loading stopped to protect memory, with more rows in the table.
	let full = $state(false);
	let held = 0;
	onDestroy(() => {
		request++; // a page still on its way must not count again
		hold(tab.id, 0);
	});
	// The server's token for the next page, for stores that page by cursor rather than by key.
	let cursor: string | undefined;

	const profile = $derived(app.profile(tab.profile));
	const production = $derived(profile?.env === 'production');
	const editableTable = $derived(!!layout && layout.key.length > 0 && !profile?.readOnly);
	const pendingCount = $derived((void pendingVersion, pending.size));
	$effect(() => app.setRisk(tab.id, pendingCount ? 'It has edits that were not applied.' : ''));
	const loaded = $derived((void version, rows.length));
	const marks = $derived(columnMarks(keys));
	// Show each column's declared type, such as numeric(4,2) or an enum, not the wire type.
	const shown = $derived(layout ? withLayoutTypes(fields, layout.fields) : fields);

	async function load(more = false) {
		if (loading && more) return;
		const id = ++request;
		loading = true;
		error = '';
		try {
			const last = rows[rows.length - 1];
			const res = await api.browse(tab.profile, {
				ref: tab.ref,
				sort: sort ? [sort] : [],
				filter: filters,
				limit: PAGE,
				after: more && !cursor && layout?.key.length ? last : undefined,
				offset: more && !cursor && !layout?.key.length ? rows.length : 0,
				cursor: more ? cursor : undefined
			});
			if (id !== request) return;
			layout = res.layout;
			if (!more) {
				fields = res.fields ?? res.layout.fields;
				rows.length = 0;
				held = 0;
			}
			for (const r of res.rows) rows.push(r);
			cursor = res.cursor;
			held += cost(res.rows);
			hold(tab.id, held);
			full = res.more && (rows.length >= RESULT_ROWS || held >= room(tab.id));
			done = !res.more || full;
			version++;
		} catch (e) {
			if (id === request) error = (e as Error).message;
		} finally {
			if (id === request) loading = false;
		}
	}

	function reload() {
		pending.clear();
		pendingVersion++;
		done = false;
		load(false);
	}

	$effect(() => {
		void tab.ref;
		untrack(reload);
		untrack(loadKeys);
	});

	// Keys only decorate the grid, so failing to read them is not an error worth showing.
	async function loadKeys() {
		const ref = tab.ref;
		try {
			const k = await api.keys(tab.profile, ref);
			if (ref === tab.ref) keys = k;
		} catch {
			keys = null;
		}
	}

	const names = () => fields.map((f) => f.name);
	const short = (v: Cell) => cellText(v, 24);

	function follow(r: number, c: number) {
		const fk = marks[fields[c]?.name]?.fk;
		if (!fk) return;
		const f = followFilters(fk, names(), rows[r]);
		if (!f) {
			app.notify('This row refers to no record: its key is NULL', 'error');
			return;
		}
		app.openBrowse(tab.profile, fk.target, f);
	}

	function setSort(field: string, desc: boolean | null) {
		if (!guardPending()) return;
		sort = desc === null ? null : { field, desc };
		reload();
	}

	function quickFilter(field: string, op: string, value: Cell) {
		if (!guardPending()) return;
		filters.push({ field, op, value });
		reload();
	}

	function sortItems(field: string): MenuItem[] {
		return [
			{ label: 'Sort ascending', action: () => setSort(field, false), disabled: sort?.field === field && !sort.desc },
			{ label: 'Sort descending', action: () => setSort(field, true), disabled: sort?.field === field && sort.desc },
			{ label: 'Clear sort', action: () => setSort(field, null), disabled: sort?.field !== field }
		];
	}

	function menu(r: number | null, c: number): MenuItem[] {
		const name = fields[c]?.name;
		if (!name || !layout?.fields.some((f) => f.name === name)) return [];
		if (r === null) {
			return [
				...sortItems(name),
				'separator',
				{ label: `Filter: ${name} is null`, icon: 'filter', action: () => quickFilter(name, 'null', null) },
				{ label: `Filter: ${name} is not null`, icon: 'filter', action: () => quickFilter(name, '!null', null) }
			];
		}
		const v = rows[r][c];
		const items: MenuItem[] = [];
		const fk = marks[name]?.fk;
		if (fk) {
			const target = fk.target[fk.target.length - 1]?.name ?? '';
			const can = !!followFilters(fk, names(), rows[r]);
			items.push({ label: `Open referenced row in ${target}`, icon: 'link', disabled: !can, action: () => follow(r, c) }, 'separator');
		}
		if (typeof v === 'string') {
			items.push(
				{ label: `Filter: ${name} = ${short(v)}`, icon: 'filter', action: () => quickFilter(name, '=', v) },
				{ label: `Filter: ${name} ≠ ${short(v)}`, icon: 'filter', action: () => quickFilter(name, '!=', v) }
			);
		} else if (v === null) {
			items.push({ label: `Filter: ${name} is null`, icon: 'filter', action: () => quickFilter(name, 'null', null) });
		}
		if (v !== null) items.push({ label: `Filter: ${name} is not null`, icon: 'filter', action: () => quickFilter(name, '!null', null) });
		return [...items, 'separator', ...sortItems(name)];
	}

	function guardPending() {
		return pending.size === 0 || confirm(`Discard ${pending.size} unsaved change(s)?`);
	}

	function toggleSort(field: string) {
		if (!guardPending()) return;
		if (sort?.field !== field) sort = { field, desc: false };
		else if (!sort.desc) sort = { field, desc: true };
		else sort = null;
		reload();
	}

	function addFilter(e: SubmitEvent) {
		e.preventDefault();
		if (!draft.field || !guardPending()) return;
		const needsValue = draft.op !== 'null' && draft.op !== '!null';
		filters.push({ field: draft.field, op: draft.op, value: needsValue ? draft.value : null });
		draft.value = '';
		reload();
	}

	function removeFilter(i: number) {
		if (!guardPending()) return;
		filters.splice(i, 1);
		reload();
	}

	function editable(r: number, c: number) {
		if (!editableTable) return false;
		return fields[c]?.kind !== 'bytes' && !shown[c]?.generated && canEdit(rows[r]?.[c]);
	}

	/** Replaces a preview with the whole value, so it edits, copies, and guards like any other. */
	async function onfetch(r: number, c: number): Promise<Cell> {
		const row = rows[r];
		const cut = row[c];
		if (!isCut(cut) || !cut.handle) return cut;
		const { value } = await api.value(tab.profile, cut.handle);
		if (rows[r] !== row) throw new Error('The table was reloaded meanwhile; try again.');
		if (isCut(value)) return value; // too large to keep
		row[c] = value;
		held += cost([[value]]) - cost([[cut]]);
		hold(tab.id, held);
		version++;
		return value;
	}

	function download(r: number, c: number) {
		const v = rows[r]?.[c];
		return isCut(v) && v.handle ? api.valueURL(tab.profile, v.handle, fields[c].name) : undefined;
	}

	function onedit(r: number, c: number, v: Cell) {
		const k = `${r}:${c}`;
		if (v === rows[r][c]) pending.delete(k);
		else pending.set(k, v);
		pendingVersion++;
	}

	function changes(): Change[] {
		const byRow = new Map<number, Change>();
		const keyIdx = layout!.key.map((k) => fields.findIndex((f) => f.name === k));
		for (const [k, v] of pending) {
			const [r, c] = k.split(':').map(Number);
			let ch = byRow.get(r);
			if (!ch) {
				ch = { key: keyIdx.map((i) => rows[r][i]), old: {}, set: {} };
				byRow.set(r, ch);
			}
			ch.old[fields[c].name] = rows[r][c];
			ch.set[fields[c].name] = v;
		}
		return [...byRow.entries()].sort((a, b) => a[0] - b[0]).map(([, ch]) => ch);
	}

	async function preview() {
		applyError = '';
		try {
			plan = await api.plan(tab.profile, tab.ref, changes());
		} catch (e) {
			app.notify((e as Error).message, 'error');
		}
	}

	async function apply() {
		if (!plan) return;
		applying = true;
		applyError = '';
		try {
			// The preview dialog is the confirmation, typed on production.
			await api.apply(tab.profile, plan.id, true);
			const n = plan.steps.length;
			plan = null;
			app.notify(`Applied ${n} change${n === 1 ? '' : 's'}`);
			reload();
		} catch (e) {
			applyError =
				e instanceof ApiError && e.code === 'conflict'
					? `${e.message}\n\nReload to see the current values, then edit again.`
					: (e as Error).message;
		} finally {
			applying = false;
		}
	}

	function discard() {
		pending.clear();
		pendingVersion++;
	}
</script>

<div class="browse">
	<div class="toolbar">
		<button class="btn" onclick={() => guardPending() && reload()} title="Reload" disabled={loading}>⟳ Reload</button>
		<form class="filter" onsubmit={addFilter}>
			<select class="input" bind:value={draft.field} aria-label="Filter column">
				<option value="">Filter column…</option>
				{#each layout?.fields ?? [] as f (f.name)}<option value={f.name}>{f.name}</option>{/each}
			</select>
			<select class="input" bind:value={draft.op} aria-label="Filter operator">
				{#each ops as o (o.op)}<option value={o.op}>{o.label}</option>{/each}
			</select>
			{#if draft.op !== 'null' && draft.op !== '!null'}
				<input class="input" bind:value={draft.value} placeholder="value" aria-label="Filter value" />
			{/if}
			<button class="btn" type="submit" disabled={!draft.field}>Add filter</button>
		</form>
		<span class="spacer"></span>
		{#if pendingCount > 0}
			<span class="badge staging">{pendingCount} pending</span>
			<button class="btn" onclick={discard}>Discard</button>
			<button class="btn primary" onclick={preview}>Preview and apply…</button>
		{/if}
	</div>

	{#if filters.length}
		<div class="chips">
			{#each filters as f, i (i)}
				<span class="chip mono">
					{f.field}
					{ops.find((o) => o.op === f.op)?.label}
					{#if f.value !== null}<q>{short(f.value)}</q>{/if}
					<button aria-label="Remove filter" onclick={() => removeFilter(i)}>✕</button>
				</span>
			{/each}
		</div>
	{/if}

	{#if layout && !editableTable}
		<div class="note">
			{#if profile?.readOnly}Read-only connection: editing is off.{:else}Not editable: {layout.note || 'no primary key'}.{/if}
		</div>
	{/if}

	{#if full}
		<div class="note" role="status">
			Stopped at {loaded.toLocaleString()} rows to protect memory. Filter to see the rest, or close other tabs and reload.
		</div>
	{/if}

	<div class="grid-wrap">
		{#if error}
			<div class="pad"><div class="error-box" role="alert">{error}</div></div>
		{:else if fields.length}
			<Grid
				fields={shown}
				{rows}
				{version}
				{sort}
				onsort={toggleSort}
				{editable}
				{pending}
				{pendingVersion}
				{onedit}
				onnearend={() => !done && !loading && load(true)}
				label={tab.title}
				{marks}
				onfollow={follow}
				{onfetch}
				{download}
				{menu}
			/>
		{:else if loading}
			<div class="pad muted">Loading…</div>
		{/if}
	</div>

	<div class="status">
		<span>{loaded.toLocaleString()}{done && !full ? '' : '+'} rows loaded</span>
		{#if layout && layout.estimate >= 0}<span class="muted">about {layout.estimate.toLocaleString()} in table</span>{/if}
		{#if loading}<span class="muted">loading…</span>{/if}
		<span class="spacer"></span>
		<span class="muted">{editableTable ? 'Double-click or Enter to edit a cell. ' : ''}Right-click for more</span>
	</div>
</div>

{#if plan}
	<Confirm
		title="Apply {plan.steps.length} change{plan.steps.length === 1 ? '' : 's'}"
		profile={tab.profile}
		{production}
		action={applying ? 'Applying…' : 'Apply'}
		busy={applying}
		onconfirm={apply}
		oncancel={() => (plan = null)}
	>
		<p>
			{plan.atomic
				? 'This exact SQL will run in one transaction; if any row changed since you read it, nothing is applied.'
				: 'This exact SQL will run, one statement at a time: this table cannot roll back, so if a row changed since you read it, the changes before it stay applied.'}
		</p>
		<pre class="preview mono">{plan.steps.map((s) => s.preview + ';').join('\n')}</pre>
		{#if applyError}<div class="error-box" role="alert">{applyError}</div>{/if}
	</Confirm>
{/if}

<style>
	.browse {
		display: flex;
		flex-direction: column;
		height: 100%;
		min-height: 0;
		background: var(--surface);
	}
	.toolbar {
		display: flex;
		align-items: center;
		gap: 8px;
		padding: 6px 8px;
		border-bottom: 1px solid var(--border);
		flex-wrap: wrap;
	}
	.filter {
		display: flex;
		gap: 4px;
		align-items: center;
	}
	.filter .input {
		height: 28px;
		max-width: 160px;
	}
	.spacer {
		flex: 1;
	}
	.chips {
		display: flex;
		flex-wrap: wrap;
		gap: 6px;
		padding: 6px 8px;
		border-bottom: 1px solid var(--border);
	}
	.chip {
		display: inline-flex;
		align-items: center;
		gap: 4px;
		padding: 2px 4px 2px 8px;
		border: 1px solid var(--border);
		border-radius: 12px;
		background: var(--surface-2);
		font-size: 12px;
	}
	.chip button {
		border: 0;
		background: none;
		cursor: pointer;
		color: var(--muted);
	}
	.note {
		padding: 6px 10px;
		color: var(--muted);
		border-bottom: 1px solid var(--border);
		background: var(--surface-2);
	}
	.grid-wrap {
		flex: 1;
		min-height: 0;
	}
	.pad {
		padding: 12px;
	}
	.status {
		display: flex;
		gap: 12px;
		padding: 4px 10px;
		border-top: 1px solid var(--border);
		font-size: 12px;
	}
	.preview {
		margin: 8px 0;
		padding: 10px;
		background: var(--surface-2);
		border-radius: var(--radius);
		white-space: pre-wrap;
		word-break: break-word;
		max-height: 40vh;
		overflow: auto;
	}
</style>
