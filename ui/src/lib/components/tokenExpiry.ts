/**
 * Expiry dates for the token forms (IMM-2843). A form takes a calendar day
 * (YYYY-MM-DD, the browser's date input) and the token stops working at the
 * end of that day, in the browser's time zone. Kept out of the component so
 * the 90-day default and the 365-day bound are testable with a fixed clock.
 */

const DAY_MS = 24 * 60 * 60 * 1000;

function pad(n: number): string {
	return String(n).padStart(2, '0');
}

/** A date as the browser's own YYYY-MM-DD, in local time. */
export function dayString(d: Date): string {
	return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

/** The calendar day `days` from now: the form's default (90) and the install token's latest (365). */
export function dayFromNow(days: number, now: Date = new Date()): string {
	const d = new Date(now.getFullYear(), now.getMonth(), now.getDate() + days);
	return dayString(d);
}

/** The end of a chosen day, in the browser's time zone. */
export function endOfDay(day: string): Date {
	return new Date(`${day}T23:59:59`);
}

/**
 * The instant to send for a chosen day. An install token may live at most 365
 * days from now, and the end of the day 365 days out is later than that, so
 * the instant is held a minute inside the bound; every other day is sent as
 * its own end.
 */
export function expiryInstant(day: string, maxDays: number | null, now: Date = new Date()): Date {
	const end = endOfDay(day);
	if (maxDays === null) return end;
	const limit = new Date(now.getTime() + maxDays * DAY_MS - 60_000);
	return end.getTime() > limit.getTime() ? limit : end;
}

/**
 * Why a chosen day is not acceptable for an install token, or null: it must
 * be set, must not be past, and may be at most `maxDays` days out.
 */
export function installExpiryProblem(day: string, maxDays: number, now: Date = new Date()): string | null {
	if (day === '') return 'Choose when the token expires: an install token must expire.';
	if (Number.isNaN(endOfDay(day).getTime())) return 'Choose a valid date.';
	if (endOfDay(day).getTime() <= now.getTime()) return 'Choose a date in the future.';
	if (day > dayFromNow(maxDays, now)) return `An install token can last at most ${maxDays} days.`;
	return null;
}
