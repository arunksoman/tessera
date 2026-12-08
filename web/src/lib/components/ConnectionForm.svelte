<script lang="ts">
	import { api, ApiError, type Files, type FormField, type Profile, type Saved } from '#lib/api.ts';
	import { colors, serverChanged } from '#lib/connections.ts';
	import { app } from '#lib/state.svelte.ts';
	import { untrack } from 'svelte';
	import Dialog from './Dialog.svelte';
	import FilePicker from './FilePicker.svelte';
	import Icon from './Icon.svelte';
	import PluginVersion from './PluginVersion.svelte';
	import TileMark from './TileMark.svelte';

	let { editing, onclose }: { editing?: Profile; onclose: () => void } = $props();
	// The form starts from the profile as it was when opened.
	const initial = untrack(() => editing);

	// The form is rendered from the tile's own Form, so a new database type needs no UI code.
	// A new connection starts by picking the type, unless there is only one.
	let step = $state<'pick' | 'form'>(initial || app.tiles.length < 2 ? 'form' : 'pick');
	let name = $state(initial?.name ?? '');
	let tileID = $state(initial?.tile ?? app.tiles[0]?.id ?? '');
	// The environment tag is set from the TUI or command line; the web form keeps it as is.
	const env = initial?.env ?? '';
	let color = $state(initial?.color ?? '');
	let readOnly = $state(initial?.readOnly ?? false);
	let noHistory = $state(initial?.noHistory ?? false);
	let values = $state<Record<string, string>>({});
	let secrets = $state<Record<string, string>>({});
	// A saved password is kept only for the same server; the API refuses to keep it otherwise.
	const moved = $derived(serverChanged(editing, app.tile(tileID), values));
	let reveal = $state<Record<string, boolean>>({});
	let busy = $state(false);
	let error = $state('');
	let saved = $state<Saved | null>(null);

	const tile = $derived(app.tile(tileID));

	// Enums and optional files are TLS modes and certificates for the built-in tiles: they go in
	// a collapsed section, so the common fields come first. A required file, such as a SQLite
	// database, stays in view.
	const advanced = (f: FormField) => f.type === 'enum' || (f.type === 'file' && !f.required);
	// A required file beside a bool named create is a file the tile can make, as SQLite's
	// database is. The picker and the status line under the path set create, so the bool
	// itself is not shown.
	const createField = $derived(tile?.form.find((f) => f.type === 'bool' && f.name === 'create'));
	const creatable = (f: FormField) => f.type === 'file' && !!f.required && !!createField;
	const newFile = $derived(createField ? values[createField.name] === 'true' : false);
	const basic = $derived(
		nextToHost((tile?.form ?? []).filter((f) => !advanced(f) && !(f === createField && tile?.form.some(creatable))))
	);
	const extra = $derived((tile?.form ?? []).filter(advanced));
	const extraTitle = $derived(extra.every((f) => /ssl|tls/i.test(f.name)) ? 'TLS and certificates' : 'Advanced');
	const extraSummary = $derived(
		extra
			.filter((f) => f.type === 'enum')
			.map((f) => values[f.name] || 'default')
			.join(', ')
	);
	// Pairs that read well side by side; anything else takes the full row. The port moves up
	// beside the host, since MySQL lists the socket between them.
	function nextToHost(fields: FormField[]): FormField[] {
		const host = fields.findIndex((f) => f.name === 'host');
		const port = fields.findIndex((f) => f.name === 'port');
		if (host < 0 || port < 0) return fields;
		const rest = fields.filter((_, i) => i !== port);
		rest.splice(rest.findIndex((f) => f.name === 'host') + 1, 0, fields[port]);
		return rest;
	}
	const span: Record<string, string> = { host: 'wide', port: 'narrow', user: 'half', password: 'half' };

	// Fill defaults for the chosen type, keeping what the profile already has.
	$effect(() => {
		const t = tile;
		if (!t) return;
		const next: Record<string, string> = {};
		for (const f of t.form) {
			if (f.type === 'secret') continue;
			next[f.name] = editing && editing.tile === t.id ? (editing.values[f.name] ?? '') : (f.default ?? '');
		}
		values = next;
		secrets = {};
	});

	// Files live on the machine running tess serve, which only a local server shows.
	let filesOK = $state(true);
	let picking = $state<FormField | null>(null);
	let status = $state<Files | null>(null);
	const pathField = $derived(tile?.form.find(creatable));

	function setCreate(on: boolean) {
		if (createField) values[createField.name] = on ? 'true' : '';
	}

	// Says what is at the path as it is typed, after a short pause.
	$effect(() => {
		const p = pathField ? (values[pathField.name] ?? '').trim() : '';
		status = null;
		if (!p || !filesOK) return;
		let live = true;
		const timer = setTimeout(async () => {
			try {
				const res = await api.files(p);
				if (live) status = res;
			} catch (e) {
				if (e instanceof ApiError && e.status === 403) filesOK = false;
			}
		}, 250);
		return () => {
			live = false;
			clearTimeout(timer);
		};
	});

	function picked(path: string, isNew: boolean) {
		const f = picking;
		picking = null;
		if (!f) return;
		values[f.name] = path;
		if (creatable(f)) setCreate(isNew);
	}

	async function browse(f: FormField) {
		try {
			await api.files('');
			picking = f;
		} catch (e) {
			if (e instanceof ApiError && e.status === 403) filesOK = false;
			app.notify(e instanceof ApiError ? e.message : String(e), 'error');
		}
	}

	function pick(id: string) {
		tileID = id;
		step = 'form';
	}

	async function save(e: SubmitEvent) {
		e.preventDefault();
		if (editing && app.risky(editing.name) && !confirm('Saving ends the sessions of this connection, and its open tabs have work that may be lost. Save anyway?')) return;
		busy = true;
		error = '';
		saved = null;
		try {
			const res = await api.saveProfile(name.trim(), {
				from: editing?.name,
				tile: tileID,
				env,
				color,
				readOnly,
				noHistory,
				values: Object.fromEntries(Object.entries(values).filter(([, v]) => v.trim() !== '')),
				secrets: Object.fromEntries(Object.entries(secrets).filter(([, v]) => v !== ''))
			});
			if (editing && editing.name !== res.name) {
				app.closeProfileTabs(editing.name);
				app.renamed(editing.name, res.name);
			}
			await app.reloadProfiles();
			if (res.connected) {
				app.used(res.name);
				app.expanded[res.name] = true;
				app.notify(`Connected to ${res.name}`);
				onclose();
			} else {
				saved = res;
			}
		} catch (err) {
			error = err instanceof ApiError ? err.message : String(err);
		} finally {
			busy = false;
		}
	}
</script>

{#snippet field(f: FormField)}
	<div class="field {span[f.name] ?? 'full'}">
		{#if f.type === 'bool'}
			<label class="check"><input id="f-{f.name}" type="checkbox" checked={values[f.name] === 'true'}
				onchange={(e) => (values[f.name] = e.currentTarget.checked ? 'true' : 'false')} /> {f.label}</label>
		{:else}
		<label for="f-{f.name}">{f.label}{#if f.required}<span class="req" aria-hidden="true">*</span>{/if}</label>
		{#if f.type === 'secret'}
			<div class="secret">
				<input id="f-{f.name}" class="input" type={reveal[f.name] ? 'text' : 'password'} bind:value={secrets[f.name]}
					autocomplete="new-password" placeholder={editing?.tile === tileID && editing.secrets[f.name] ? (moved ? 'Enter again: the server changed' : 'Saved; leave blank to keep') : ''} />
				<button type="button" class="btn ghost icon" aria-label={reveal[f.name] ? 'Hide' : 'Show'} aria-pressed={!!reveal[f.name]}
					onclick={() => (reveal[f.name] = !reveal[f.name])}><Icon name={reveal[f.name] ? 'eyeOff' : 'eye'} /></button>
			</div>
		{:else if f.type === 'enum'}
			<select id="f-{f.name}" class="input" bind:value={values[f.name]}>
				{#if !f.required}<option value="">(default)</option>{/if}
				{#each f.options ?? [] as o (o)}<option value={o}>{o}</option>{/each}
			</select>
		{:else if f.type === 'file'}
			<div class="path">
				<input id="f-{f.name}" class="input" bind:value={values[f.name]} required={f.required} autocomplete="off"
					spellcheck="false" placeholder={creatable(f) ? 'Browse, or type a path to a new or existing file' : 'Path on this machine'} />
				{#if filesOK}
					<button type="button" class="btn" onclick={() => browse(f)}><Icon name="folderOpen" /> Browse…</button>
				{/if}
			</div>
			{#if creatable(f) && status}
				<p class="file-status" aria-live="polite">
					{#if status.kind === 'file'}
						<span class="ok"><Icon name="check" size={14} /> Existing file</span>
					{:else if status.kind === 'dir'}
						<span class="bad">That is a folder. Browse into it and pick a file.</span>
					{:else if !status.parentExists}
						<span class="bad">The folder {status.parent} does not exist.</span>
					{:else if newFile}
						<span class="new"><Icon name="filePlus" size={14} /> New file: tess creates it when you connect.</span>
						<button type="button" class="linkish" onclick={() => setCreate(false)}>Don't create</button>
					{:else}
						<span class="warn-text">No file here yet.</span>
						<button type="button" class="linkish" onclick={() => setCreate(true)}>Create it on connect</button>
					{/if}
					{#if status.path !== (values[f.name] ?? '').trim()}<span class="resolved" title={status.path}>{status.path}</span>{/if}
				</p>
			{/if}
		{:else}
			<input id="f-{f.name}" class="input" bind:value={values[f.name]} required={f.required}
				inputmode={f.type === 'int' ? 'numeric' : undefined} pattern={f.type === 'int' ? '[0-9]*' : undefined}
				placeholder={f.type === 'file' ? 'Path on this machine' : ''} autocomplete="off" />
		{/if}
		{/if}
	</div>
{/snippet}

{#if step === 'pick'}
	<Dialog title="New connection" {onclose}>
		<p class="lead">Choose a database type.</p>
		<div class="types">
			{#each app.tiles as t (t.id)}
				<button type="button" class="type" onclick={() => pick(t.id)}>
					<TileMark tile={t.id} size={32} all />
					<span>{t.name}</span>
					<PluginVersion tile={t} />
				</button>
			{/each}
		</div>
		{#snippet footer()}
			<button class="btn" type="button" onclick={onclose}>Cancel</button>
		{/snippet}
	</Dialog>
{:else}
	<Dialog title={editing ? `Edit ${editing.name}` : 'New connection'} {onclose}>
		<form id="conn-form" onsubmit={save}>
			<div class="kind">
				<TileMark tile={tileID} size={24} all />
				<strong>{tile?.name ?? tileID}</strong>
				<PluginVersion {tile} />
				{#if !editing && app.tiles.length > 1}
					<button type="button" class="btn ghost change" onclick={() => (step = 'pick')}>Change</button>
				{/if}
			</div>

			<div class="fields">
				{#each basic as f (f.name)}{@render field(f)}{/each}
			</div>

			{#if extra.length}
				<details>
					<summary>{extraTitle}{#if extraSummary}<span class="muted mode">· {extraSummary}</span>{/if}</summary>
					<div class="fields">
						{#each extra as f (f.name)}{@render field(f)}{/each}
					</div>
				</details>
			{/if}

			<h3>Save as</h3>
			<div class="fields">
				<div class="field full">
					<label for="f-name">Connection name<span class="req" aria-hidden="true">*</span></label>
					<input id="f-name" class="input" bind:value={name} required pattern="[A-Za-z0-9][A-Za-z0-9_.\-]*"
						title="Letters, digits, '_', '.', and '-'" placeholder="e.g. app-dev" autocomplete="off" />
				</div>
			</div>

			<fieldset class="colors">
				<legend>Colour</legend>
				{#each colors as c (c.name)}
					<label class="swatch conn-{c.name || 'none'}" title={c.label}>
						<input type="radio" name="color" value={c.name} bind:group={color} aria-label={c.label} />
					</label>
				{/each}
			</fieldset>

			<div class="options">
				<label class="check"><input type="checkbox" bind:checked={readOnly} /> Read-only</label>
				<label class="check"><input type="checkbox" bind:checked={noHistory} /> Keep no query history</label>
			</div>

			{#if error}<p class="error-box" role="alert">{error}</p>{/if}
			{#if saved}
				<div class="error-box" role="alert"><strong>Saved, but could not connect.</strong><br />{saved.error}</div>
			{/if}
			{#each saved?.warnings ?? [] as w (w)}<p class="warn">⚠ {w}</p>{/each}
		</form>

		{#snippet footer()}
			{#if saved}<button class="btn" type="button" onclick={onclose}>Close anyway</button>{/if}
			<button class="btn" type="button" onclick={onclose}>Cancel</button>
			<button class="btn primary" type="submit" form="conn-form" disabled={busy}>{busy ? 'Connecting…' : 'Save and connect'}</button>
		{/snippet}
	</Dialog>
{/if}

{#if picking}
	<FilePicker title={creatable(picking) ? 'Choose or create a database file' : 'Choose ' + picking.label.toLowerCase()}
		start={values[picking.name] ?? ''} allowNew={creatable(picking)} databases={creatable(picking)}
		onpick={picked} onclose={() => (picking = null)} />
{/if}

<style>
	.lead {
		margin: 0 0 12px;
		color: var(--muted);
	}
	.types {
		display: grid;
		grid-template-columns: repeat(auto-fill, minmax(140px, 1fr));
		gap: 10px;
	}
	.type {
		display: flex;
		flex-direction: column;
		align-items: center;
		gap: 10px;
		padding: 18px 10px;
		border: 1px solid var(--border);
		border-radius: 6px;
		background: var(--surface);
		cursor: pointer;
		font-weight: 500;
	}
	.type:hover {
		background: var(--hover);
		border-color: var(--lapis);
	}
	.kind {
		display: flex;
		align-items: center;
		gap: 10px;
		padding-bottom: 12px;
		margin-bottom: 12px;
		border-bottom: 1px solid var(--border);
	}
	.change {
		margin-left: auto;
		color: var(--lapis);
	}
	.fields {
		display: grid;
		grid-template-columns: repeat(6, 1fr);
		gap: 10px 12px;
	}
	.field {
		display: flex;
		flex-direction: column;
		gap: 4px;
		min-width: 0;
		grid-column: span 6;
	}
	.field.wide {
		grid-column: span 4;
	}
	.field.narrow {
		grid-column: span 2;
	}
	.field.half {
		grid-column: span 3;
	}
	@media (max-width: 480px) {
		.field.wide,
		.field.narrow,
		.field.half {
			grid-column: span 6;
		}
	}
	label {
		color: var(--muted);
		font-size: 12px;
	}
	.secret {
		display: flex;
		position: relative;
	}
	.secret .input {
		flex: 1;
		padding-right: 34px;
	}
	.secret .btn {
		position: absolute;
		right: 1px;
		top: 1px;
		color: var(--muted);
	}
	details {
		margin-top: 14px;
		padding: 8px 12px;
		border: 1px solid var(--border);
		border-radius: 6px;
		background: var(--surface-2);
	}
	details[open] > .fields {
		margin: 8px 0 4px;
	}
	summary {
		cursor: pointer;
		font-weight: 500;
	}
	.mode {
		margin-left: 6px;
		font-weight: 400;
	}
	h3 {
		margin: 18px 0 8px;
		font-size: 13px;
		font-weight: 600;
	}
	.colors {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 8px;
		margin: 12px 0 0;
		padding: 0;
		border: 0;
	}
	legend {
		padding: 0;
		margin-bottom: 6px;
		color: var(--muted);
		font-size: 12px;
	}
	/* Round swatches; the radio inside stays focusable and is announced by its colour name. */
	.swatch {
		position: relative;
		width: 22px;
		height: 22px;
		border-radius: 50%;
		background: var(--conn);
		border: 2px solid var(--conn);
		cursor: pointer;
	}
	.swatch.conn-none {
		border-color: var(--muted);
	}
	.swatch input {
		position: absolute;
		inset: 0;
		margin: 0;
		opacity: 0;
		cursor: pointer;
	}
	.swatch:has(input:checked) {
		box-shadow:
			0 0 0 2px var(--surface),
			0 0 0 4px var(--text);
	}
	.swatch:has(input:focus-visible) {
		outline: 2px solid var(--lapis);
		outline-offset: 4px;
	}
	.options {
		display: flex;
		flex-wrap: wrap;
		gap: 6px 18px;
		margin-top: 12px;
	}
	.check {
		display: flex;
		align-items: center;
		gap: 6px;
		color: var(--text);
		font-size: 13px;
	}
	.path {
		display: flex;
		gap: 6px;
	}
	.path .input {
		flex: 1;
		min-width: 0;
	}
	.path .btn {
		gap: 6px;
		white-space: nowrap;
	}
	.file-status {
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 4px 10px;
		margin: 2px 0 0;
		font-size: 12px;
		color: var(--muted);
	}
	.file-status span {
		display: inline-flex;
		align-items: center;
		gap: 4px;
	}
	.file-status .ok {
		color: var(--success);
	}
	.file-status .new {
		color: var(--verdigris);
	}
	.file-status .warn-text {
		color: var(--warning);
	}
	.file-status .bad {
		color: var(--danger);
	}
	.resolved {
		flex-basis: 100%;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-family: var(--font-mono);
	}
	.linkish {
		padding: 0;
		border: 0;
		background: none;
		color: var(--lapis);
		cursor: pointer;
		font: inherit;
		text-decoration: underline;
	}
	.req {
		color: var(--danger);
		margin-left: 2px;
	}
	.error-box {
		margin: 12px 0 0;
	}
	.warn {
		color: var(--warning);
		margin: 8px 0 0;
	}
</style>
