import { sveltekit } from '@sveltejs/kit/vite';
import { svelteTesting } from '@testing-library/svelte/vite';
import { defineConfig } from 'vitest/config';

export default defineConfig({
	plugins: [sveltekit(), svelteTesting()],
	server: {
		// `pnpm dev` against a local API (`go run ./cmd/huddle-go serve`):
		// the same paths the dev ingress sends to the API, so the app stays
		// same-origin and the session cookie works.
		proxy: Object.fromEntries(
			['/api', '/auth', '/health', '/files', '/view'].map((p) => [p, 'http://localhost:8080'])
		)
	},
	test: {
		environment: 'happy-dom',
		// applyPalette (IMM-2802) adds a Google Fonts <link>; a test must never reach the network for it.
		environmentOptions: { happyDOM: { settings: { disableCSSFileLoading: true, handleDisabledFileLoadingAsSuccess: true } } },
		include: ['src/**/*.test.ts'],
		// The page-level tests mount whole routes under happy-dom and use fake timers for every wait, so a test's wall time
		// is render CPU, not waiting. It measured once at about 3 s with every core busy, against the 5 s default, and CI
		// has been seen failing at 5 s (IMM-2704). The bound only matters when a test hangs. Hooks are mock setup, so
		// they keep a shorter bound: a hung beforeEach would otherwise cost the whole file times the test timeout.
		testTimeout: 30_000,
		hookTimeout: 10_000,
		setupFiles: ['src/test-setup.ts']
	}
});
