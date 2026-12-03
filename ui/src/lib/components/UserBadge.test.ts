import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/svelte';
import { UserBadge } from '@andrewmyhre/web-base-ui';

describe('UserBadge', () => {
	it('shows the name and the avatar', () => {
		const { container } = render(UserBadge, {
			props: { name: 'Robin Vale', avatar: 'https://lh3.googleusercontent.com/a/robin' }
		});
		expect(screen.getByText('Robin Vale')).toBeTruthy();
		const img = container.querySelector('img.avatar');
		expect(img?.getAttribute('src')).toBe('https://lh3.googleusercontent.com/a/robin');
		expect(img?.getAttribute('referrerpolicy')).toBe('no-referrer');
	});

	it('falls back to initials when there is no avatar', () => {
		const { container } = render(UserBadge, { props: { name: 'Robin Vale', avatar: '' } });
		expect(container.querySelector('img')).toBeNull();
		expect(screen.getByText('RV')).toBeTruthy();
	});
});
