<script lang="ts">
	import { setSignedOutHandler, type Profile } from '#lib/api.ts';
	import BrowseTab from '#lib/components/BrowseTab.svelte';
	import Confirm from '#lib/components/Confirm.svelte';
	import ConnectionForm from '#lib/components/ConnectionForm.svelte';
	import Sidebar from '#lib/components/Sidebar.svelte';
	import Icon from '#lib/components/Icon.svelte';
	import ObjectDialogs from '#lib/components/ObjectDialogs.svelte';
	import SqlTab from '#lib/components/SqlTab.svelte';
	import StartPage from '#lib/components/StartPage.svelte';
	import StructureTab from '#lib/components/StructureTab.svelte';
	import TileMark from '#lib/components/TileMark.svelte';
	import { colorOf, summary } from '#lib/connections.ts';
	import { app, type Theme } from '#lib/state.svelte.ts';

	let form = $state<{ editing?: Profile } | null>(null);
	let sidebar = $state(280);
	let loaded = $state(false);

	setSignedOutHandler(() => (app.signedOut = true));
	$effect(() => {
		app.load().then(() => {
			if (!app.loadError) app.restoreTabs();
			loaded = true;
		});
	});
	// Nothing is saved until what an earlier page saved was read.
	const keep = $derived(loaded && !app.loadError ? app.snapshot() : '');
	$effect(() => {
		const saved = keep;
		if (!saved) return;
		const t = setTimeout(() => app.saveTabs(saved), 300);
		return () => clearTimeout(t);
	});

	function beforeunload(e: BeforeUnloadEvent) {
		if (app.risky()) e.preventDefault();
	}

	function pagehide() {
		if (keep) app.saveTabs(keep);
		app.leave();
	}

	const tab = $derived(app.activeTab);
	const tabProfile = $derived(tab ? app.profile(tab.profile) : undefined);
	const tabColor = $derived(colorOf(tabProfile?.color));

	// Keys from design.md section 12. Alt+T and Alt+W, because browsers keep Ctrl+T and Ctrl+W.
	function keydown(e: KeyboardEvent) {
		if (form || app.closing) return;
		if (e.altKey && !e.ctrlKey && !e.metaKey) {
			const k = e.key.toLowerCase();
			if (k === 't') {
				const p = tab?.profile ?? app.profiles[0]?.name;
				if (p) app.openSQL(p);
			} else if (k === 'w' && app.active) app.askClose(app.active);
			else if (e.key === ']') app.cycleTab(1);
			else if (e.key === '[') app.cycleTab(-1);
			else return;
			e.preventDefault();
		}
	}

	function startResize(e: PointerEvent) {
		const target = e.currentTarget as HTMLElement;
		target.setPointerCapture(e.pointerId);
		const move = (ev: PointerEvent) => (sidebar = Math.min(600, Math.max(180, ev.clientX)));
		const up = () => {
			target.removeEventListener('pointermove', move);
			target.removeEventListener('pointerup', up);
		};
		target.addEventListener('pointermove', move);
		target.addEventListener('pointerup', up);
	}
</script>

<svelte:window onkeydown={keydown} onbeforeunload={beforeunload} onpagehide={pagehide} />

{#if app.signedOut}
	<main class="center">
		<div class="card">
			<h1>Signed out</h1>
			<p>This browser's session ended, usually because tess serve restarted.</p>
			<p>Open the new link that <code>tess serve</code> printed in its terminal.</p>
		</div>
	</main>
{:else}
	<div class="shell" style:--sidebar="{sidebar}px">
		<header class="top">
			<span class="logo" aria-hidden="true">
				<i></i><i></i><i></i><i class="n"></i><i></i><i class="n"></i><i class="n"></i><i></i><i class="n"></i>
			</span>
			<strong>Tessera</strong>
			<span class="spacer"></span>
			<label class="theme">
				<span class="muted">Theme</span>
				<select class="input" value={app.theme} onchange={(e) => app.setTheme(e.currentTarget.value as Theme)}>
					<option value="system">System</option>
					<option value="light">Light</option>
					<option value="dark">Dark</option>
				</select>
			</label>
		</header>

		<aside class="side">
			<Sidebar onedit={(p) => (form = { editing: p })} />
		</aside>
		<div class="gutter" role="separator" aria-orientation="vertical" aria-label="Resize sidebar" onpointerdown={startResize}></div>

		<main class="main">
			{#if app.loadError}
				<div class="pad"><div class="error-box" role="alert">Could not reach tess serve: {app.loadError}</div></div>
			{:else if app.tabs.length === 0}
				<StartPage {loaded} onnew={() => (form = {})} onedit={(p) => (form = { editing: p })} />
			{:else}
				<!-- Not a tablist: each entry has a close button, which a tablist may not hold. -->
				<div class="tabs" role="group" aria-label="Open tabs">
					{#each app.tabs as t (t.id)}
						<div class="tab conn-{colorOf(app.profile(t.profile)?.color)}" class:on={t.id === app.active}>
							<button aria-current={t.id === app.active} class="tab-label" onclick={() => (app.active = t.id)} title={t.title}>
								<TileMark tile={app.profile(t.profile)?.tile ?? ''} size={14} />
								<span class="kind"><Icon name={{ sql: 'query', browse: 'table', structure: 'wrench' }[t.kind] as 'query'} size={13} /></span>
								<span class="text">{t.kind === 'sql' ? t.title : `${t.profile} · ${t.title}`}</span>
							</button>
							<button class="close" aria-label="Close {t.title}" onclick={() => app.askClose(t.id)}><Icon name="close" size={13} /></button>
						</div>
					{/each}
				</div>
				<div class="panes">
					{#each app.tabs as t (t.id)}
						<!-- Tabs stay mounted, so editors and results survive switching. -->
						<div class="pane" class:on={t.id === app.active}>
							{#if t.kind === 'sql'}<SqlTab tab={t} />{:else if t.kind === 'structure'}<StructureTab tab={t} />{:else}<BrowseTab
									tab={t}
								/>{/if}
						</div>
					{/each}
				</div>
			{/if}
		</main>

		<!-- One footer across the window, in the active connection's colour. -->
		<footer class="conn-{tabColor}">
			<span class="version" title="tess version">Tessera {app.version}</span>
			{#if tabProfile}
				<TileMark tile={tabProfile.tile} size={13} />
				<strong>{tabProfile.name}</strong>
				<span class="addr">{summary(tabProfile)}</span>
				{#if tabProfile.readOnly}<span class="badge ro">read-only</span>{/if}
			{/if}
			{#each app.jobs as j (j.id)}
				<span class="job" role="status">
					<span class="spin" aria-hidden="true"></span>{j.label}…
					<button class="job-cancel" onclick={j.cancel}>Cancel</button>
				</span>
			{/each}
		</footer>
	</div>
{/if}

{#if form}
	<ConnectionForm editing={form.editing} onclose={() => (form = null)} />
{/if}

{#if app.dialog}
	{#key app.dialog}<ObjectDialogs dialog={app.dialog} />{/key}
{/if}

{#if app.closing}
	{@const t = app.closing}
	<Confirm
		title="Close {t.title}?"
		profile={t.profile}
		production={false}
		action="Close tab"
		onconfirm={() => {
			app.closing = null;
			app.closeTab(t.id);
		}}
		oncancel={() => (app.closing = null)}
	>
		<p>{app.risks[t.id]}</p>
	</Confirm>
{/if}

{#if app.toast}
	<div class="toast {app.toast.kind}" role="status">{app.toast.text}</div>
{/if}

<style>
	.shell {
		display: grid;
		grid-template-columns: var(--sidebar) 4px 1fr;
		grid-template-rows: 40px 1fr var(--footer);
		height: 100%;
	}
	.top {
		grid-column: 1 / -1;
		display: flex;
		align-items: center;
		gap: 10px;
		padding: 0 12px;
		background: var(--surface);
		border-bottom: 1px solid var(--border);
	}
	.logo {
		display: grid;
		grid-template-columns: repeat(3, 6px);
		gap: 1.5px;
	}
	.logo i {
		width: 6px;
		height: 6px;
		border-radius: 1px;
		background: var(--lapis);
	}
	.logo i.n {
		background: var(--border);
	}
	.spacer {
		flex: 1;
	}
	.theme {
		display: flex;
		align-items: center;
		gap: 6px;
	}
	.theme .input {
		height: 28px;
	}
	.side {
		grid-row: 2;
		min-height: 0;
		border-right: 1px solid var(--border);
	}
	.gutter {
		grid-row: 2;
		cursor: col-resize;
		background: var(--plaster);
	}
	.main {
		grid-row: 2;
		grid-column: 3;
		display: flex;
		flex-direction: column;
		min-width: 0;
		min-height: 0;
	}
	.tabs {
		display: flex;
		gap: 2px;
		padding: 4px 6px 0;
		background: var(--plaster);
		border-bottom: 1px solid var(--border);
		overflow-x: auto;
		flex: none;
	}
	.tab {
		display: flex;
		align-items: center;
		max-width: 260px;
		border: 1px solid transparent;
		border-bottom: 0;
		border-radius: var(--radius) var(--radius) 0 0;
	}
	.tab.on {
		background: var(--surface);
		border-color: var(--border);
	}
	/* Tabs carry their connection's colour along the top edge. */
	.tab:not(.conn-none) {
		box-shadow: inset 0 3px 0 var(--conn);
	}
	.tab-label {
		display: flex;
		align-items: center;
		gap: 6px;
		min-width: 0;
		border: 0;
		background: none;
		padding: 6px 4px 6px 10px;
		cursor: pointer;
		color: var(--muted);
	}
	.tab.on .tab-label {
		color: var(--text);
	}
	.kind {
		display: inline-flex;
		color: var(--muted);
	}
	.text {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}
	.close {
		display: inline-flex;
		align-items: center;
		align-self: stretch;
		border: 0;
		background: none;
		cursor: pointer;
		color: var(--muted);
		padding: 0 8px;
		font-size: 11px;
	}
	.close:hover {
		color: var(--text);
	}
	/* Solid colour, with text colour picked per palette entry for contrast. */
	footer {
		grid-row: 3;
		grid-column: 1 / -1;
		display: flex;
		align-items: center;
		gap: 8px;
		min-width: 0;
		padding: 0 12px;
		background: var(--conn);
		color: var(--on-conn);
		font-size: 11px;
		white-space: nowrap;
		overflow: hidden;
	}
	footer.conn-none {
		background: var(--surface);
		color: var(--muted);
		border-top: 1px solid var(--border);
	}
	/* The version sits under the sidebar; connection details start where the content does. */
	.version {
		flex: none;
		width: calc(var(--sidebar) - 8px);
		overflow: hidden;
		text-overflow: ellipsis;
	}
	footer strong,
	footer :global(.logos) {
		color: inherit;
	}
	footer span {
		overflow: hidden;
		text-overflow: ellipsis;
	}
	.addr {
		opacity: 0.85;
	}
	.job {
		display: inline-flex;
		align-items: center;
		gap: 6px;
		margin-left: auto;
		flex: none;
	}
	.spin {
		width: 10px;
		height: 10px;
		border: 2px solid currentColor;
		border-right-color: transparent;
		border-radius: 50%;
		animation: spin 0.8s linear infinite;
	}
	@keyframes spin {
		to {
			transform: rotate(360deg);
		}
	}
	@media (prefers-reduced-motion: reduce) {
		.spin {
			animation: none;
		}
	}
	.job-cancel {
		border: 1px solid currentColor;
		border-radius: 3px;
		background: none;
		color: inherit;
		font-size: 11px;
		padding: 0 6px;
		cursor: pointer;
	}
	.panes {
		flex: 1;
		min-height: 0;
		position: relative;
	}
	.pane {
		position: absolute;
		inset: 0;
		display: none;
	}
	.pane.on {
		display: block;
	}
	.center {
		display: flex;
		align-items: center;
		justify-content: center;
		height: 100%;
		padding: 16px;
	}
	.card {
		max-width: 520px;
		padding: 24px;
		background: var(--surface);
		border: 1px solid var(--border);
		border-radius: 6px;
	}
	.card h1 {
		margin: 0 0 8px;
		font-size: 18px;
	}
	.pad {
		padding: 16px;
	}
	.toast {
		position: fixed;
		right: 16px;
		bottom: 16px;
		padding: 8px 14px;
		border-radius: var(--radius);
		background: var(--text);
		color: var(--surface);
		max-width: 420px;
		z-index: 10;
	}
	.toast.error {
		background: var(--danger);
		color: #fff;
	}
	@media (max-width: 720px) {
		.shell {
			grid-template-columns: 1fr;
			grid-template-rows: 40px 40% 0 1fr var(--footer);
		}
		.main {
			grid-row: 4;
			grid-column: 1;
		}
		footer {
			grid-row: 5;
		}
		.version {
			width: auto;
		}
		.side {
			border-right: 0;
			border-bottom: 1px solid var(--border);
		}
		.gutter {
			display: none;
		}
	}
</style>
