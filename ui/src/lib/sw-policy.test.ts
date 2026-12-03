import { describe, it, expect } from 'vitest';
import { API_PREFIXES, PACKAGE_API_PREFIXES, isApiPath, strategyFor } from './sw-policy';

const origin = 'https://huddle-dev.immutablesoftware.dev';
// A precache that wrongly lists API paths too: the bypass must still win.
const precached = new Set(['/', '/_app/immutable/entry/start.js', '/manifest.webmanifest', '/api/v1/me', '/auth/google']);

const get = (path: string, mode = 'cors') => ({ method: 'GET', url: origin + path, mode });

describe('strategyFor', () => {
	it.each([
		'/auth/google',
		'/auth/google/callback?state=s&code=c',
		'/api/v1/auth/logout',
		'/api/v1/me',
		'/api/v1/providers',
		'/api/v1/providers/00000000-0000-4000-8000-000000000000',
		'/api/v1/openapi.json',
		'/api/v2/anything',
		'/health',
		'/files/11111111-1111-4111-8111-111111111111/docs/a.pdf',
		'/files/p/a.png?organization=acme',
		'/view/abc.def/docs/index.html',
		'/view/abc.def/docs/style.css',
		'/me',
		'/openapi.json'
	])('never handles API path %s, as a fetch or as a navigation', (path) => {
		expect(strategyFor(get(path), origin, precached)).toBe('bypass');
		expect(strategyFor(get(path, 'navigate'), origin, precached)).toBe('bypass');
	});

	it('bypasses anything but GET', () => {
		expect(strategyFor({ method: 'POST', url: origin + '/', mode: 'cors' }, origin, precached)).toBe('bypass');
	});

	it('bypasses other origins, such as the Google avatar', () => {
		const avatar = { method: 'GET', url: 'https://lh3.googleusercontent.com/a/robin', mode: 'no-cors' };
		expect(strategyFor(avatar, origin, precached)).toBe('bypass');
	});

	it('serves precached build assets from the cache', () => {
		expect(strategyFor(get('/_app/immutable/entry/start.js'), origin, precached)).toBe('cache-first');
		expect(strategyFor(get('/manifest.webmanifest'), origin, precached)).toBe('cache-first');
	});

	it('treats an app navigation as the shell, even to a precached path', () => {
		expect(strategyFor(get('/settings', 'navigate'), origin, precached)).toBe('shell');
		expect(strategyFor(get('/', 'navigate'), origin, precached)).toBe('shell');
	});

	it('leaves an unknown non-navigation request alone', () => {
		expect(strategyFor(get('/unknown.png'), origin, precached)).toBe('bypass');
	});
});

describe('isApiPath', () => {
	it('matches whole segments only', () => {
		expect(isApiPath('/api')).toBe(true);
		expect(isApiPath('/api/v1/me')).toBe(true);
		expect(isApiPath('/apiary')).toBe(false);
		expect(isApiPath('/settings')).toBe(false);
		expect(isApiPath('/auth')).toBe(true);
		expect(isApiPath('/authors')).toBe(false);
		expect(isApiPath('/files/p/a.txt')).toBe(true);
		expect(isApiPath('/filesystem')).toBe(false);
		expect(isApiPath('/view/tok/a.html')).toBe(true);
		expect(isApiPath('/viewer')).toBe(false);
		expect(isApiPath('/')).toBe(false);
	});
});

describe('API_PREFIXES', () => {
	it('covers every prefix the package policy bypasses, so the reserved slugs see them all', () => {
		expect(PACKAGE_API_PREFIXES.length).toBeGreaterThan(0);
		for (const p of PACKAGE_API_PREFIXES) expect(API_PREFIXES as readonly string[], p).toContain(p);
	});

	it('is exactly what isApiPath bypasses', () => {
		for (const p of API_PREFIXES) expect(isApiPath(p), p).toBe(true);
		expect(isApiPath('/memo')).toBe(false);
	});
});
