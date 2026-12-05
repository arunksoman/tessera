<script lang="ts">
	import type { Cell, Field } from '#lib/api.ts';
	import { cellSource, cellText, formatSize, isCut, keepNewlines, needsRoom } from '#lib/cells.ts';
	import { rowJSON, rowTSV, type Mark } from '#lib/keys.ts';
	import { copyText, type MenuAt, type MenuItem } from '#lib/menu.ts';
	import { app } from '#lib/state.svelte.ts';
	import { tick } from 'svelte';
	import ContextMenu from './ContextMenu.svelte';
	import Dialog from './Dialog.svelte';
	import Icon from './Icon.svelte';

	// A row-virtualized grid: only visible rows are in the DOM. Values render as text only.
	let {
		fields,
		rows,
		version = 0,
		sort = null,
		onsort,
		editable,
		pending,
		pendingVersion = 0,
		onedit,
		onnearend,
		label = 'Results',
		marks = {},
		onfollow,
		onfetch,
		download,
		menu
	}: {
		fields: Field[];
		rows: Cell[][];
		version?: number;
		sort?: { field: string; desc: boolean } | null;
		onsort?: (field: string) => void;
		editable?: (r: number, c: number) => boolean;
		pending?: Map<string, Cell>;
		pendingVersion?: number;
		onedit?: (r: number, c: number, v: Cell) => void;
		onnearend?: () => void;
		label?: string;
		/** Primary and foreign key columns, by name. */
		marks?: Record<string, Mark>;
		/** Opens the record a foreign key cell refers to. */
		onfollow?: (r: number, c: number) => void;
		/** Fetches the whole of a previewed value and keeps it in rows. Throws if it cannot. */
		onfetch?: (r: number, c: number) => Promise<Cell>;
		/** A link to the whole of a previewed value, or nothing when it cannot be fetched. */
		download?: (r: number, c: number) => string | undefined;
		/** Extra context menu items for a cell, or for a column header when r is null. */
		menu?: (r: number | null, c: number) => MenuItem[];
	} = $props();

	const ROW = 28;
	const OVERSCAN = 6;
	const NUM_W = 56;

	let viewport: HTMLDivElement;
	let scrollTop = $state(0);
	let height = $state(400);
	let widths = $state<number[]>([]);
	let active = $state<{ r: number; c: number } | null>(null);
	let editing = $state<{ r: number; c: number; text: string; isNull: boolean } | null>(null);
	let viewing = $state<{ title: string; text: string; note: string; link?: string } | null>(null);
	// A value too long or tall for the editor in its cell.
	let large = $state<{ r: number; c: number; text: string; original: string } | null>(null);
	let fetching = $state(false);
	let menuAt = $state<MenuAt | null>(null);

	$effect(() => {
		// New result shape: size columns from their names and types, reset the cursor.
		widths = fields.map((f) => Math.min(340, Math.max(90, f.name.length * 8 + (f.type?.length ?? 0) * 6 + 56)));
		active = null;
		editing = null;
		large = null;
	});

	const count = $derived((void version, rows.length));
	const first = $derived(Math.max(0, Math.floor(scrollTop / ROW) - OVERSCAN));
	const last = $derived(Math.min(count, Math.ceil((scrollTop + height) / ROW) + OVERSCAN));
	const visible = $derived.by(() => {
		void version;
		void pendingVersion;
		const out: number[] = [];
		for (let r = first; r < last; r++) out.push(r);
		return out;
	});
	const template = $derived(`${NUM_W}px ${widths.map((w) => w + 'px').join(' ')}`);
	const totalWidth = $derived(NUM_W + widths.reduce((a, b) => a + b, 0));

	$effect(() => {
		if (onnearend && count > 0 && last >= count - OVERSCAN) onnearend();
	});

	function valueAt(r: number, c: number): Cell {
		// Rows live in a plain array, so read the counters to redraw when it changes.
		void version;
		void pendingVersion;
		const p = pending?.get(`${r}:${c}`);
		return p !== undefined ? p : rows[r][c];
	}
	const isPending = (r: number, c: number) => (void pendingVersion, !!pending?.has(`${r}:${c}`));

	function startResize(e: PointerEvent, c: number) {
		e.preventDefault();
		e.stopPropagation();
		const startX = e.clientX;
		const start = widths[c];
		const target = e.currentTarget as HTMLElement;
		target.setPointerCapture(e.pointerId);
		const move = (ev: PointerEvent) => (widths[c] = Math.max(48, start + ev.clientX - startX));
		const up = () => {
			target.removeEventListener('pointermove', move);
			target.removeEventListener('pointerup', up);
		};
		target.addEventListener('pointermove', move);
		target.addEventListener('pointerup', up);
	}

	function scrollIntoView(r: number) {
		const top = r * ROW;
		if (top < viewport.scrollTop) viewport.scrollTop = top;
		else if (top + ROW * 2 > viewport.scrollTop + height) viewport.scrollTop = top + ROW * 2 - height;
	}

	function select(r: number, c: number) {
		active = { r: Math.max(0, Math.min(count - 1, r)), c: Math.max(0, Math.min(fields.length - 1, c)) };
		scrollIntoView(active.r);
	}

	/** The value at a cell, fetched first if only a preview is loaded and the rest can be read. */
	async function whole(r: number, c: number): Promise<Cell> {
		const v = valueAt(r, c);
		if (!isCut(v) || !v.handle || !onfetch) return v;
		fetching = true;
		try {
			return await onfetch(r, c);
		} finally {
			fetching = false;
		}
	}

	/** Runs f on whole values, and says why not when one cannot be had. */
	async function withWhole(r: number, cols: number[], f: (values: Cell[]) => void) {
		try {
			const values: Cell[] = [];
			for (const c of cols) values.push(await whole(r, c));
			const cut = values.find(isCut);
			if (!cut) return f(values);
			app.notify(
				cut.handle
					? `This value is ${formatSize(cut.size)}, too large to load here. Use View value to download it.`
					: 'Only a preview of this value is loaded. Export every row to get all of it.',
				'error'
			);
		} catch (e) {
			app.notify((e as Error).message, 'error');
		}
	}

	function open(r: number, c: number) {
		if (!editable?.(r, c)) return view(r, c);
		const v = valueAt(r, c);
		// Synchronous for a value already here, so typing right after Enter goes into the editor.
		if (!isCut(v)) return edit(r, c, v);
		return withWhole(r, [c], ([got]) => edit(r, c, got));
	}

	function edit(r: number, c: number, v: Cell) {
		if (v !== null && typeof v !== 'string') return view(r, c);
		const text = v ?? '';
		if (needsRoom(text)) large = { r, c, text, original: text };
		else editing = { r, c, text, isNull: v === null };
	}

	async function view(r: number, c: number) {
		try {
			const v = await whole(r, c);
			const note = isCut(v) ? `The first ${formatSize(cellSource(v).length)} of ${formatSize(v.size)}.` : '';
			viewing = { title: fields[c].name, text: typeof v === 'string' ? v : cellText(v, 5_000_000), note, link: isCut(v) ? download?.(r, c) : undefined };
		} catch (e) {
			app.notify((e as Error).message, 'error');
		}
	}

	const fullText = (v: Cell) => (v === null ? '' : typeof v === 'string' ? v : cellText(v, 5_000_000));
	const copyCell = (r: number, c: number) => withWhole(r, [c], ([v]) => copyText(fullText(v)));
	const copyRow = (r: number, text: (row: Cell[]) => string) =>
		withWhole(
			r,
			fields.map((_, c) => c),
			(row) => copyText(text(row))
		);

	function cellItems(r: number, c: number): MenuItem[] {
		const v = valueAt(r, c);
		const canEdit = !!editable?.(r, c);
		const items: MenuItem[] = [
			{ label: 'Copy value', icon: 'copy', hint: 'Ctrl+C', action: () => copyCell(r, c) },
			{ label: 'Copy row', action: () => copyRow(r, rowTSV) },
			{ label: 'Copy row as JSON', action: () => copyRow(r, (row) => rowJSON(fields.map((f) => f.name), row)) },
			{ label: 'Copy column name', action: () => copyText(fields[c].name) },
			'separator',
			{ label: 'View value', icon: 'eye', hint: canEdit ? '' : 'Enter', action: () => view(r, c) }
		];
		if (canEdit) {
			items.push({ label: 'Edit cell', icon: 'edit', hint: 'Enter', action: () => open(r, c) });
			items.push({ label: 'Set NULL', disabled: v === null, action: () => withWhole(r, [c], () => onedit?.(r, c, null)) });
		}
		if (isPending(r, c)) items.push({ label: 'Revert change', action: () => onedit?.(r, c, rows[r][c]) });
		return [...items, 'separator', ...(menu?.(r, c) ?? [])];
	}

	function openMenu(x: number, y: number, r: number | null, c: number) {
		if (r !== null) active = { r, c };
		const header: MenuItem[] = [
			{ label: 'Copy column name', icon: 'copy', action: () => copyText(fields[c].name) },
			'separator',
			...(menu?.(null, c) ?? [])
		];
		menuAt = { x, y, items: r === null ? header : cellItems(r, c) };
	}

	function contextMenu(e: MouseEvent, r: number | null, c: number) {
		if (editing) return;
		e.preventDefault();
		openMenu(e.clientX, e.clientY, r, c);
	}

	const followable = (c: number) => !!onfollow && !!marks[fields[c]?.name]?.fk;

	function headerTitle(f: Field) {
		const m = marks[f.name];
		let t = f.name + (f.type ? ` ${f.type}` : '');
		if (m?.pk) t += '\nPrimary key';
		if (f.generated) t += '\nGenerated by the database, so it cannot be edited';
		if (m?.fk) t += `\nReferences ${m.fk.target[m.fk.target.length - 1]?.name}(${m.fk.targetFields.join(', ')})`;
		return t;
	}

	function commit(v: Cell) {
		if (!editing) return;
		onedit?.(editing.r, editing.c, v);
		editing = null;
		viewport.focus();
	}

	function keydown(e: KeyboardEvent) {
		if (editing || !count) return;
		const a = active ?? { r: 0, c: 0 };
		const page = Math.max(1, Math.floor(height / ROW) - 1);
		const moves: Record<string, () => void> = {
			ArrowDown: () => select(a.r + 1, a.c),
			ArrowUp: () => select(a.r - 1, a.c),
			ArrowRight: () => select(a.r, a.c + 1),
			ArrowLeft: () => select(a.r, a.c - 1),
			PageDown: () => select(a.r + page, a.c),
			PageUp: () => select(a.r - page, a.c),
			Home: () => select(e.ctrlKey ? 0 : a.r, 0),
			End: () => select(e.ctrlKey ? count - 1 : a.r, fields.length - 1),
			Enter: () => active && open(a.r, a.c),
			F2: () => active && open(a.r, a.c)
		};
		if (e.key === 'ContextMenu' || (e.shiftKey && e.key === 'F10')) {
			// Opens on the active cell, or the first one when none is active yet.
			e.preventDefault();
			select(a.r, a.c);
			tick().then(() => {
				const cell = viewport.querySelector('.td.active')?.getBoundingClientRect();
				openMenu(cell ? cell.left + 8 : 0, cell ? cell.bottom : 0, a.r, a.c);
			});
		} else if (moves[e.key]) {
			e.preventDefault();
			moves[e.key]();
		} else if ((e.ctrlKey || e.metaKey) && e.key === 'c' && active) {
			copyCell(a.r, a.c);
		}
	}

	function focusStart(el: HTMLTextAreaElement) {
		el.focus();
		el.setSelectionRange(0, 0);
	}

	function editKey(e: KeyboardEvent) {
		if (!editing) return;
		if (e.key === 'Enter' && !e.shiftKey) {
			e.preventDefault();
			commit(editing.isNull ? null : editing.text);
		} else if (e.key === 'Escape') {
			e.preventDefault();
			e.stopPropagation();
			editing = null;
			viewport.focus();
		}
	}

	function commitLarge(v: Cell) {
		if (!large) return;
		onedit?.(large.r, large.c, v);
		large = null;
		viewport.focus();
	}

	function focusInput(el: HTMLTextAreaElement) {
		el.focus();
		el.select();
	}
</script>

<div
	class="grid"
	role="grid"
	aria-label={label}
	aria-rowcount={count + 1}
	aria-colcount={fields.length}
	tabindex="0"
	bind:this={viewport}
	bind:clientHeight={height}
	onscroll={() => (scrollTop = viewport.scrollTop)}
	onkeydown={keydown}
	aria-busy={fetching}
	style:--cols={template}
>
	<div class="header" role="row" style:width="{totalWidth}px">
		<div class="num" role="columnheader">#</div>
		{#each fields as f, c (c)}
			{@const m = marks[f.name]}
			<!-- The header menu is a mouse shortcut: the cell menu (Shift+F10) offers the same sorts. -->
			<!-- svelte-ignore a11y_interactive_supports_focus -->
			<div
				class="th"
				role="columnheader"
				aria-sort={sort && sort.field === f.name ? (sort.desc ? 'descending' : 'ascending') : undefined}
				oncontextmenu={(e) => contextMenu(e, null, c)}
			>
				<button class="th-label" title={headerTitle(f)} disabled={!onsort} onclick={() => onsort?.(f.name)}>
					{#if m?.pk}<span class="keymark pk"><Icon name="key" size={12} /><span class="sr">primary key</span></span>{/if}
					{#if m?.fk}<span class="keymark fk"><Icon name="link" size={12} /><span class="sr">foreign key</span></span>{/if}
					<span class="name">{f.name}</span>
					{#if f.type}<span class="type">{f.type}</span>{/if}
					{#if sort && sort.field === f.name}<span class="arrow">{sort.desc ? '▼' : '▲'}</span>{/if}
				</button>
				<span class="resize" role="separator" aria-orientation="vertical" onpointerdown={(e) => startResize(e, c)}></span>
			</div>
		{/each}
	</div>
	<div class="body" style:height="{count * ROW}px" style:width="{totalWidth}px">
		{#each visible as r (r)}
			<div class="tr" role="row" aria-rowindex={r + 2} style:transform="translateY({r * ROW}px)">
				<div class="num" role="rowheader">{r + 1}</div>
				{#each fields as f, c (c)}
					{@const v = valueAt(r, c)}
					<!-- Keys are handled on the grid itself, following the ARIA grid pattern. -->
					<!-- svelte-ignore a11y_click_events_have_key_events -->
					<div
						class="td"
						role="gridcell"
						tabindex="-1"
						class:null={v === null}
						class:pending={isPending(r, c)}
						class:cut={isCut(v)}
						title={isCut(v) ? `A preview of ${formatSize(v.size)}` : undefined}
						class:active={active?.r === r && active?.c === c}
						class:numeric={f.kind === 'int' || f.kind === 'decimal' || f.kind === 'float'}
						class:link={followable(c) && v !== null}
						onclick={() => (active = { r, c })}
						ondblclick={() => open(r, c)}
						oncontextmenu={(e) => contextMenu(e, r, c)}
					>
						{#if editing?.r === r && editing?.c === c}
							<div class="editor">
								<textarea
									class="mono"
									rows="1"
									aria-label="Edit {f.name}"
									bind:value={editing.text}
									placeholder={editing.isNull ? 'NULL' : ''}
									oninput={() => editing && (editing.isNull = false)}
									onkeydown={editKey}
									onblur={() => editing && commit(editing.isNull ? null : editing.text)}
									use:focusInput
								></textarea>
								<button class="null-btn" title="Set NULL" onmousedown={(e) => { e.preventDefault(); commit(null); }}>NULL</button>
							</div>
						{:else}
							{cellText(v)}
							{#if followable(c) && v !== null}
								<button
									class="follow"
									tabindex="-1"
									title="Open the referenced row"
									aria-label="Open the referenced row"
									onclick={(e) => {
										e.stopPropagation();
										onfollow?.(r, c);
									}}
									ondblclick={(e) => e.stopPropagation()}
								>
									<Icon name="link" size={12} />
								</button>
							{/if}
						{/if}
					</div>
				{/each}
			</div>
		{/each}
	</div>
</div>

{#if menuAt}
	<ContextMenu x={menuAt.x} y={menuAt.y} items={menuAt.items} label="Cell actions" onclose={() => (menuAt = null)} />
{/if}

{#if viewing}
	<Dialog title={viewing.title} wide onclose={() => (viewing = null)}>
		{#if viewing.note}
			<p class="muted" role="status">
				{viewing.note}
				{#if viewing.link}<a href={viewing.link} download>Download all of it</a>{:else}Export every row to get all of it.{/if}
			</p>
		{/if}
		<pre class="value mono">{viewing.text}</pre>
	</Dialog>
{/if}

{#if large}
	<Dialog title="Edit {fields[large.c]?.name}" wide onclose={() => (large = null)}>
		<textarea class="large mono" aria-label="Edit {fields[large.c]?.name}" bind:value={large.text} spellcheck="false" use:focusStart></textarea>
		{#snippet footer()}
			<button class="btn" onclick={() => commitLarge(null)}>Set NULL</button>
			<span class="spacer"></span>
			<button class="btn" onclick={() => (large = null)}>Cancel</button>
			<button
				class="btn primary"
				onclick={() => large && commitLarge(large.text === large.original ? large.original : keepNewlines(large.original, large.text))}>Keep change</button
			>
		{/snippet}
	</Dialog>
{/if}

<style>
	.grid {
		position: relative;
		overflow: auto;
		height: 100%;
		background: var(--surface);
		font-family: var(--font-mono);
		font-size: 12px;
		contain: strict;
	}
	.grid:focus-visible {
		outline-offset: -2px;
	}
	.header {
		position: sticky;
		top: 0;
		z-index: 2;
		display: grid;
		grid-template-columns: var(--cols);
		height: var(--row);
		background: var(--surface-2);
		border-bottom: 1px solid var(--border);
		font-family: var(--font-ui);
		font-weight: 600;
	}
	.th {
		position: relative;
		display: flex;
		border-right: 1px solid var(--border);
		min-width: 0;
	}
	.th-label {
		display: flex;
		align-items: center;
		gap: 4px;
		width: 100%;
		min-width: 0;
		border: 0;
		background: none;
		padding: 0 8px;
		cursor: pointer;
		font-weight: 600;
		text-align: left;
	}
	.th-label:disabled {
		cursor: default;
		opacity: 1;
	}
	.name {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.arrow {
		color: var(--lapis);
		font-size: 9px;
	}
	.type {
		flex: 0 1 auto;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		color: var(--muted);
		font-family: var(--font-mono);
		font-size: 10px;
		font-weight: 400;
	}
	.keymark {
		display: inline-flex;
		flex: none;
	}
	.keymark.pk {
		color: var(--ochre);
	}
	.keymark.fk {
		color: var(--verdigris);
	}
	.sr {
		position: absolute;
		width: 1px;
		height: 1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}
	.td.link {
		padding-right: 26px;
	}
	.follow {
		position: absolute;
		right: 4px;
		top: 5px;
		display: none;
		align-items: center;
		justify-content: center;
		width: 18px;
		height: 18px;
		padding: 0;
		border: 1px solid var(--border);
		border-radius: 3px;
		background: var(--surface);
		color: var(--verdigris);
		cursor: pointer;
	}
	.td:hover .follow,
	.td.active .follow {
		display: inline-flex;
	}
	.follow:hover {
		border-color: var(--verdigris);
	}
	.resize {
		position: absolute;
		right: -3px;
		top: 0;
		bottom: 0;
		width: 6px;
		cursor: col-resize;
		z-index: 1;
	}
	.body {
		position: relative;
	}
	.tr {
		position: absolute;
		left: 0;
		top: 0;
		display: grid;
		grid-template-columns: var(--cols);
		height: var(--row);
		width: 100%;
	}
	.tr:hover .td,
	.tr:hover .num {
		background: var(--hover);
	}
	.num {
		position: sticky;
		left: 0;
		z-index: 1;
		padding: 0 8px;
		line-height: var(--row);
		text-align: right;
		color: var(--muted);
		background: var(--surface-2);
		border-right: 1px solid var(--border);
		border-bottom: 1px solid var(--border);
		font-size: 11px;
	}
	.header .num {
		z-index: 3;
		line-height: var(--row);
	}
	.td {
		position: relative;
		padding: 0 8px;
		line-height: var(--row);
		white-space: nowrap;
		overflow: hidden;
		text-overflow: ellipsis;
		border-right: 1px solid var(--border);
		border-bottom: 1px solid var(--border);
		background: var(--surface);
		cursor: default;
	}
	.td.numeric {
		text-align: right;
		font-variant-numeric: tabular-nums;
	}
	.td.null {
		color: var(--muted);
		font-style: italic;
	}
	/* A marker for the rest of a previewed value. */
	.td.cut {
		border-right: 3px double var(--slate);
	}
	.large {
		width: 100%;
		height: 55vh;
		resize: vertical;
		border: 1px solid var(--border);
		border-radius: var(--radius);
		background: var(--surface);
		padding: 8px;
		font-size: 12px;
		line-height: 1.5;
	}
	.spacer {
		flex: 1;
	}
	.td.pending {
		background: var(--pending);
	}
	.td.active {
		outline: 2px solid var(--lapis);
		outline-offset: -2px;
	}
	.editor {
		position: absolute;
		inset: 0;
		display: flex;
		z-index: 4;
	}
	.editor textarea {
		flex: 1;
		min-width: 0;
		resize: none;
		border: 2px solid var(--lapis);
		background: var(--surface);
		padding: 4px 6px;
		font-size: 12px;
		line-height: 16px;
		outline: none;
	}
	.null-btn {
		border: 1px solid var(--border);
		background: var(--surface-2);
		font-size: 10px;
		padding: 0 4px;
		cursor: pointer;
	}
	.value {
		margin: 0;
		white-space: pre-wrap;
		word-break: break-word;
		max-height: 60vh;
		overflow: auto;
	}
</style>
