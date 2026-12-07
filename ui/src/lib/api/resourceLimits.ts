/**
 * The optional pod limits of a profile or a workflow step (IMM-3094): memory limit, memory request and cpu limit, as
 * Kubernetes quantities ("4Gi", "1500m"). The checks mirror harness/runtime/resources.go: memory at most 8Gi, cpu at most 4,
 * every value above zero, and a memory request no more than the memory limit (2Gi when none is set). The server stays the
 * authority and its 422 text is shown as it is.
 */
export interface ResourceLimits {
	memory_limit: string;
	memory_request: string;
	cpu_limit: string;
}

export const MAX_MEMORY_BYTES = 8 * 1024 ** 3;
export const MAX_CPU = 4;
const DEFAULT_MEMORY_LIMIT_BYTES = 2 * 1024 ** 3;

const QUANTITY = /^([0-9]+(?:\.[0-9]+)?)(Ki|Mi|Gi|Ti|Pi|Ei|k|M|G|T|P|E|m)?$/;
const FACTOR: Record<string, number> = {
	'': 1,
	m: 1e-3,
	k: 1e3,
	M: 1e6,
	G: 1e9,
	T: 1e12,
	P: 1e15,
	E: 1e18,
	Ki: 1024,
	Mi: 1024 ** 2,
	Gi: 1024 ** 3,
	Ti: 1024 ** 4,
	Pi: 1024 ** 5,
	Ei: 1024 ** 6
};

/** The value of a quantity in its base unit (bytes, cores), or null when it is not one. */
export function parseQuantity(s: string): number | null {
	const m = QUANTITY.exec(s.trim());
	return m ? Number(m[1]) * FACTOR[m[2] ?? ''] : null;
}

function check(name: string, raw: string, max: number, maxText: string): string | null {
	const v = raw.trim();
	if (v === '') return null;
	const q = parseQuantity(v);
	if (q === null) return `${name} “${v}” is not a Kubernetes quantity (for example ${name === 'CPU limit' ? '2 or 1500m' : '4Gi'}).`;
	if (q <= 0) return `${name} “${v}” must be more than zero.`;
	if (q > max) return `${name} “${v}” is over the most allowed, ${maxText}.`;
	return null;
}

/**
 * The first problem with the three fields, in words, or null when they are fine. An empty field is not a problem.
 * `ceiling` is the install's ceiling when the person may read it (the global Admin): a value above a field's ceiling is
 * a problem here as it is a 422 on the server. Without one, or with an empty field, the server decides (it holds the
 * value to the image's own).
 */
export function validateResourceLimits(l: ResourceLimits, ceiling?: ResourceLimits | null): string | null {
	const err = check('Memory limit', l.memory_limit, MAX_MEMORY_BYTES, '8Gi') ?? check('Memory request', l.memory_request, MAX_MEMORY_BYTES, '8Gi') ?? check('CPU limit', l.cpu_limit, MAX_CPU, '4');
	if (err) return err;
	const over = ceiling ? overCeiling(l, ceiling) : null;
	if (over) return over;
	if (l.memory_request.trim() !== '') {
		const limit = l.memory_limit.trim() !== '' ? parseQuantity(l.memory_limit)! : DEFAULT_MEMORY_LIMIT_BYTES;
		if (parseQuantity(l.memory_request)! > limit) {
			return `Memory request “${l.memory_request.trim()}” is over the memory limit${l.memory_limit.trim() === '' ? ' (2Gi when none is set)' : ''}.`;
		}
	}
	return null;
}

function overCeiling(l: ResourceLimits, c: ResourceLimits): string | null {
	for (const [key, name] of [['memory_limit', 'Memory limit'], ['memory_request', 'Memory request'], ['cpu_limit', 'CPU limit']] as const) {
		const v = l[key].trim();
		const max = c[key].trim();
		if (v === '' || max === '') continue;
		const q = parseQuantity(v);
		const m = parseQuantity(max);
		if (q !== null && m !== null && q > m) return `${name} “${v}” is over the ceiling the Admin set, ${max}. A global Admin can raise it in Settings > Images.`;
	}
	return null;
}

/** The ceiling as a sentence for a form's hint, or '' when no field has one. */
export function ceilingHint(c: ResourceLimits | null | undefined): string {
	if (!c) return '';
	const parts = [c.memory_limit && `memory limit ${c.memory_limit}`, c.memory_request && `memory request ${c.memory_request}`, c.cpu_limit && `${c.cpu_limit} CPU`].filter((x) => !!x);
	return parts.length > 0 ? `Most the Admin allows here: ${parts.join(', ')}.` : '';
}

/** A compact summary of the limits that are set, such as "4Gi / 2 CPU", or '' when none is. */
export function limitsSummary(l: Partial<Record<keyof ResourceLimits, string | null | undefined>>): string {
	return [l.memory_limit, l.memory_request ? `${l.memory_request} requested` : '', l.cpu_limit ? `${l.cpu_limit} CPU` : ''].filter((x) => !!x).join(' / ');
}
