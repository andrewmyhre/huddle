/**
 * The rules the API applies to a new MCP server (server/projectmcpservers.go),
 * mirrored so the form can say why a value is refused while it is typed. The
 * API stays the authority (it also resolves the host and refuses a private
 * address, and a header name that frames the request): a 422 is shown as well.
 */
export const MCP_NAME_PATTERN = /^[a-z]([a-z0-9]|_[a-z0-9])*$/;
export const MCP_NAME_MAX = 20;
export const MCP_RESERVED_NAME = 'huddle';
export const MCP_HEADER_MAX = 64;
const HEADER_TOKEN = /^[!#$%&'*+.^_`|~0-9A-Za-z-]+$/;

/** Why a name is refused, or null. */
export function mcpNameProblem(name: string): string | null {
	if (name === '') return 'Enter a name.';
	if (name.length > MCP_NAME_MAX) return `A name is at most ${MCP_NAME_MAX} characters.`;
	if (!/^[a-z]/.test(name)) return 'A name starts with a lower-case letter.';
	if (name.endsWith('_')) return 'A name does not end with an underscore.';
	if (name.includes('__')) return 'A name has no double underscore: use a single underscore between words.';
	if (!MCP_NAME_PATTERN.test(name)) return 'A name is lower-case letters, digits and single underscores.';
	if (name === MCP_RESERVED_NAME) return 'huddle is reserved for the session’s own tools.';
	return null;
}

/** The prefix of a personal server's name (docs/mcp-servers.md): its tools are mcp__my_<name>__<tool>. */
export const MCP_PERSONAL_PREFIX = 'my_';

/** Why a personal server's name is refused, or null: the general rules, plus the my_ prefix. */
export function mcpPersonalNameProblem(name: string): string | null {
	if (name === '') return 'Enter a name.';
	if (!name.startsWith(MCP_PERSONAL_PREFIX)) return `A personal server’s name starts with ${MCP_PERSONAL_PREFIX}.`;
	return mcpNameProblem(name);
}

/** Why a url is refused, or null: https, no user name or password, no query. */
export function mcpUrlProblem(raw: string): string | null {
	if (raw === '') return 'Enter the server’s address.';
	let u: URL;
	try {
		u = new URL(raw);
	} catch {
		return 'That is not a web address. Start with https://.';
	}
	if (u.protocol !== 'https:') return 'The address must start with https://.';
	if (u.username !== '' || u.password !== '') return 'The address cannot carry a user name or password.';
	if (raw.split('#')[0].includes('?')) return 'The address cannot have a query string (anything after ?).';
	return null;
}

/** Why a header name is refused, or null. */
export function mcpHeaderProblem(name: string): string | null {
	if (name === '') return 'Enter the header’s name.';
	if (name.length > MCP_HEADER_MAX || !HEADER_TOKEN.test(name)) return `A header name is letters, digits and - _ . and similar, at most ${MCP_HEADER_MAX} characters.`;
	return null;
}

/** The host of a server's url, for the list. */
export function mcpHost(url: string): string {
	try {
		return new URL(url).host;
	} catch {
		return url;
	}
}
