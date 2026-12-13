// Starts tess on a throwaway profile folder, for the browser checks in this folder.
import { spawn, spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';

export const bin = process.argv[2] ?? (process.platform === 'win32' ? './tess.exe' : './tess');

export function workspace() {
	const dir = mkdtempSync(path.join(tmpdir(), 'tess-e2e-'));
	const env = { ...process.env, TESSERA_CONFIG_DIR: dir, TESSERA_PASSPHRASE: 'browser-check-only' };
	return {
		dir,
		run(args, input = '') {
			const r = spawnSync(bin, args, { env, input, encoding: 'utf8' });
			if (r.status !== 0) throw new Error(`tess ${args.join(' ')}: ${r.stderr}`);
		},
		/** One server per page, because a launch link works once. */
		async serve() {
			const srv = spawn(bin, ['serve', '--no-browser'], { env });
			const url = await new Promise((resolve, reject) => {
				let out = '';
				const take = (b) => {
					out += b;
					const m = out.match(/https?:\/\/\S+/);
					if (m) resolve(m[0]);
				};
				srv.stdout.on('data', take);
				srv.stderr.on('data', take);
				srv.on('exit', (c) => reject(new Error(`serve exited ${c}: ${out}`)));
			});
			// Windows cannot remove the SQLite file while the server still has it open.
			return { url, stop: () => new Promise((done) => (srv.once('exit', done), srv.kill())) };
		},
		remove: () => rmSync(dir, { recursive: true, force: true, maxRetries: 5, retryDelay: 200 })
	};
}

/** Adds a SQLite connection called demo, with two related tables. */
export function demo(ws) {
	ws.run(['profile', 'add', 'demo', '--tile', 'sqlite', '--set', `path=${path.join(ws.dir, 'demo.db')}`, '--set', 'create=true']);
	// Written with Node's own SQLite, as a user would with the sqlite3 client.
	const db = new DatabaseSync(path.join(ws.dir, 'demo.db'));
	db.exec(`
		CREATE TABLE customers (id INTEGER PRIMARY KEY, name TEXT NOT NULL, note TEXT);
		CREATE TABLE orders (id INTEGER PRIMARY KEY, customer_id INTEGER REFERENCES customers (id), total DECIMAL(10,2));
		CREATE INDEX orders_customer ON orders (customer_id);
		INSERT INTO customers VALUES (1, 'Ada', 'first'), (2, 'Alan', NULL);
		INSERT INTO orders VALUES (1, 1, '9.50'), (2, 2, '7.25');`);
	db.close();
}

export async function sqlTab(page, url) {
	await page.goto(url);
	await page.getByTitle('Open a SQL tab on demo').click();
	await page.locator('.cm-content').waitFor();
}

export async function runSQL(page, sql) {
	await page.locator('.cm-content').click();
	await page.keyboard.press('Control+A');
	await page.keyboard.insertText(sql);
	await page.keyboard.press('Escape');
	await page.keyboard.press('Control+Enter');
}

/** Opens a table from the tree, expanding what is closed on the way. */
export async function openTable(page, name) {
	const label = page.locator('button.label', { hasText: name }).first();
	for (let i = 0; i < 6 && !(await label.isVisible()); i++) {
		const closed = page.getByRole('button', { name: 'Expand' }).first();
		if (await closed.isVisible()) await closed.click();
		await page.waitForTimeout(300);
	}
	await label.click();
	return label;
}
