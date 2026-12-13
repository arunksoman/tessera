import type { Theme } from './state.svelte.ts';

const names: Record<Theme, string> = { system: 'System', light: 'Light', dark: 'Dark' };

/** The theme the theme button switches to: System, Light, Dark, and round again. */
export function nextTheme(t: Theme): Theme {
	return t === 'system' ? 'light' : t === 'light' ? 'dark' : 'system';
}

/** The theme button's accessible name and tooltip. */
export function themeLabel(t: Theme): string {
	return `Theme: ${names[t]}. Switch to ${names[nextTheme(t)]}`;
}
