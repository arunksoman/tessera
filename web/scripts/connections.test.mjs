// Run with: npm test
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { colorOf, colors, filterProfiles, parseRecent, relativeTime, renameRecent, serverChanged, summary, touchRecent } from '../src/lib/connections.ts';

const profile = (name, values = {}, tile = 'postgres') => ({ name, tile, readOnly: false, noHistory: false, values, secrets: {} });

test('summary shows user, address, and database', () => {
	assert.equal(summary(profile('a', { host: 'db.local', port: '5432', user: 'app', database: 'shop' })), 'app@db.local:5432/shop');
	assert.equal(summary(profile('a', { host: 'db.local' })), 'db.local');
	assert.equal(summary(profile('a', { socket: '/run/mysqld.sock', database: 'x' })), '/run/mysqld.sock/x');
	assert.equal(summary(profile('a', {})), '');
});

test('colorOf accepts only palette names', () => {
	assert.deepEqual(colors.map((c) => c.name), ['', 'red', 'orange', 'yellow', 'green', 'cyan', 'blue', 'purple', 'pink']);
	assert.equal(colorOf('green'), 'green');
	assert.equal(colorOf(''), 'none');
	assert.equal(colorOf(undefined), 'none');
	// Anything else, such as CSS from a hand-edited config, shows no colour.
	assert.equal(colorOf('#ff0000'), 'none');
	assert.equal(colorOf('red;x'), 'none');
});

test('touchRecent puts the latest first, once, and keeps ten', () => {
	let list = [];
	for (let i = 0; i < 12; i++) list = touchRecent(list, `c${i}`, 1000 + i);
	assert.equal(list.length, 10);
	assert.equal(list[0].name, 'c11');
	list = touchRecent(list, 'c5', 5000);
	assert.deepEqual(list.slice(0, 2).map((r) => r.name), ['c5', 'c11']);
	assert.equal(list.filter((r) => r.name === 'c5').length, 1);
	assert.equal(list[0].at, 5000);
});

test('renameRecent follows a renamed profile', () => {
	const list = renameRecent([{ name: 'old', at: 1 }, { name: 'new', at: 0 }], 'old', 'new');
	assert.deepEqual(list, [{ name: 'new', at: 1 }]);
});

test('parseRecent ignores anything malformed', () => {
	assert.deepEqual(parseRecent(null), []);
	assert.deepEqual(parseRecent('not json'), []);
	assert.deepEqual(parseRecent('{"a":1}'), []);
	assert.deepEqual(parseRecent('[{"name":"a","at":1},{"name":2},{"at":3},null]'), [{ name: 'a', at: 1 }]);
});

test('relativeTime reads like a person would say it', () => {
	const now = Date.UTC(2026, 10, 15, 12);
	assert.equal(relativeTime(now - 20_000, now), 'just now');
	assert.equal(relativeTime(now - 5 * 60_000, now), '5 minutes ago');
	assert.equal(relativeTime(now - 3 * 3600_000, now), '3 hours ago');
	assert.equal(relativeTime(now - 86400_000, now), 'yesterday');
	assert.equal(relativeTime(now - 90 * 86400_000, now), '3 months ago');
	assert.equal(relativeTime(now - 400 * 86400_000, now), 'last year');
});

test('filterProfiles matches name, database type, and address', () => {
	const ps = [profile('shop-prod', { host: 'db1' }), profile('blog', { host: 'mysql.local' }, 'mysql'), profile('crm', { host: 'x' })];
	assert.deepEqual(filterProfiles(ps, '').map((p) => p.name), ['shop-prod', 'blog', 'crm']);
	assert.deepEqual(filterProfiles(ps, 'SHOP').map((p) => p.name), ['shop-prod']);
	assert.deepEqual(filterProfiles(ps, 'mysql').map((p) => p.name), ['blog']);
	assert.deepEqual(filterProfiles(ps, 'db1').map((p) => p.name), ['shop-prod']);
});

// sameServer comes from GET /api/tiles, as engine.SameServerKeys gives it.
const sameServer = ['create', 'database', 'user'];
const pg = {
	id: 'postgres',
	sameServer,
	form: [
		{ name: 'host', type: 'text', default: '127.0.0.1' },
		{ name: 'port', type: 'int', default: '5432' },
		{ name: 'user', type: 'text' },
		{ name: 'password', type: 'secret' },
		{ name: 'database', type: 'text' },
		{ name: 'sslmode', type: 'enum', default: 'verify-full', options: ['disable', 'verify-full'] }
	]
};
const plug = {
	id: 'urlplug',
	sameServer,
	form: [
		{ name: 'url', type: 'text' },
		{ name: 'database', type: 'text' },
		{ name: 'token', type: 'secret' },
		{ name: 'compress', type: 'bool' },
		{ name: 'mode', type: 'enum', options: ['safe', 'weak'] }
	]
};

test('serverChanged says when a saved password must be entered again', () => {
	const p = profile('app', { host: 'db', port: '5432', database: 'shop' });
	assert.equal(serverChanged(p, pg, { host: 'db', port: '5432', database: 'other', user: 'u' }), false);
	assert.equal(serverChanged(p, pg, { host: 'db', port: '5432', database: 'shop', sslmode: 'verify-full' }), false);
	assert.equal(serverChanged(p, pg, { host: 'db2', port: '5432' }), true);
	assert.equal(serverChanged(p, pg, { host: 'db', port: '6432' }), true);
	assert.equal(serverChanged(p, pg, { host: 'db', port: '5432', sslmode: 'disable' }), true);
	assert.equal(serverChanged(p, { ...pg, id: 'mysql' }, { host: 'db', port: '5432' }), true);
	assert.equal(serverChanged(undefined, pg, { host: 'db' }), false);
	// A setting outside the form, which the form drops, counts too.
	assert.equal(serverChanged(profile('app', { host: 'db', options: '-c x=y' }), pg, { host: 'db' }), true);
});

test('serverChanged counts any setting a tile names, except the same-server ones', () => {
	const p = profile('kv', { url: 'https://a', database: 'd' }, 'urlplug');
	assert.equal(serverChanged(p, plug, { url: 'https://a', database: 'other' }), false);
	assert.equal(serverChanged(p, plug, { url: ' https://a ', database: 'd', compress: 'false', mode: 'safe' }), false);
	assert.equal(serverChanged(p, plug, { url: 'https://evil', database: 'd' }), true);
	assert.equal(serverChanged(p, plug, { url: 'https://a', compress: 'true' }), true);
	assert.equal(serverChanged(p, plug, { url: 'https://a', mode: 'weak' }), true);
	// With no list from the API, nothing is known to be safe.
	assert.equal(serverChanged(p, { ...plug, sameServer: undefined }, { url: 'https://a', database: 'other' }), true);
	// A tile that is not loaded keeps no secret.
	assert.equal(serverChanged(p, undefined, { url: 'https://a', database: 'd' }), true);
});
