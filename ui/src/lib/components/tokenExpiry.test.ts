import { describe, it, expect } from 'vitest';
import { dayFromNow, dayString, endOfDay, expiryInstant, installExpiryProblem } from './tokenExpiry';

// A fixed clock at local noon, so every local-day assertion is stable.
const NOW = new Date(2026, 10, 27, 12, 0, 0);

describe('token expiry days (IMM-2843)', () => {
	it('names the day 90 and 365 days out, in local time', () => {
		expect(dayFromNow(90, NOW)).toBe('2027-02-25');
		expect(dayFromNow(365, NOW)).toBe('2027-11-27');
		expect(dayString(new Date(2026, 0, 5))).toBe('2026-01-05');
	});

	it('sends the end of the chosen day for a project or organization token', () => {
		expect(expiryInstant('2027-02-25', null, NOW).getTime()).toBe(endOfDay('2027-02-25').getTime());
	});

	it('holds the end of day 365 inside the 365-day bound for an install token', () => {
		const sent = expiryInstant(dayFromNow(365, NOW), 365, NOW);
		expect(sent.getTime()).toBeLessThan(NOW.getTime() + 365 * 86_400_000);
		// A nearer day is sent as its own end.
		expect(expiryInstant('2027-02-25', 365, NOW).getTime()).toBe(endOfDay('2027-02-25').getTime());
	});

	it('refuses an empty, past or more-than-365-day install expiry, and accepts the bounds', () => {
		expect(installExpiryProblem('', 365, NOW)).toMatch(/must expire/);
		expect(installExpiryProblem('2026-11-26', 365, NOW)).toMatch(/future/);
		expect(installExpiryProblem(dayFromNow(366, NOW), 365, NOW)).toMatch(/at most 365 days/);
		expect(installExpiryProblem(dayFromNow(365, NOW), 365, NOW)).toBeNull();
		expect(installExpiryProblem(dayFromNow(90, NOW), 365, NOW)).toBeNull();
		expect(installExpiryProblem('2026-11-27', 365, NOW)).toBeNull();
	});
});
