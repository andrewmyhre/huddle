/**
 * Where the MCP OAuth callback sends the browser back to (IMM-2677; the
 * redirect is IMM-2674 phase 2, PR #405):
 *
 *   /projects?edit=<id>&tab=mcp&mcp_server=<name>&mcp_result=connected
 *   /projects?edit=<id>&tab=mcp&mcp_result=error&mcp_server=<name>&mcp_error=<code>
 *
 * Matches the callback in server/mcpoauth.go. A flag is only a hint to show a
 * message: the server list the tab then loads is the truth, and no value here
 * is ever shown unchecked (a name must fit the name rule, a code maps to fixed
 * text), so a crafted link cannot put its own words on the page.
 */
export const MCP_CALLBACK_PARAMS = ['mcp_result', 'mcp_server', 'mcp_error'] as const;

export type McpCallback = { result: 'connected' | 'error'; server: string; error: string };

const NAME = /^[a-z]([a-z0-9]|_[a-z0-9])*$/;

/** The fixed text for each reason the callback may name. Unknown codes get the last. */
export const MCP_ERROR_TEXT: Record<string, string> = {
	denied: 'The sign-in was cancelled or refused at the server.',
	expired: 'The sign-in took too long or was already used. Try Connect again.',
	user: 'The sign-in was started by someone else. Try Connect again.',
	server: 'The server could not be reached or did not answer properly.',
	exchange: 'The server did not accept the sign-in. Try again.',
	failed: 'The sign-in did not complete. Try again.'
};
export const MCP_ERROR_FALLBACK = 'The sign-in did not complete. Try again.';

export function parseMcpCallback(params: URLSearchParams): McpCallback | null {
	const result = params.get('mcp_result');
	if (result !== 'connected' && result !== 'error') return null;
	const server = params.get('mcp_server') ?? '';
	return {
		result,
		server: server.length <= 20 && NAME.test(server) ? server : '',
		error: result === 'error' ? (params.get('mcp_error') ?? '') : ''
	};
}

/** The text a callback shows. */
export function mcpCallbackText(c: McpCallback): string {
	const who = c.server ? ` ${c.server}` : '';
	if (c.result === 'connected') return `Connected${who}.`;
	return `Could not connect${who}: ${Object.hasOwn(MCP_ERROR_TEXT, c.error) ? MCP_ERROR_TEXT[c.error] : MCP_ERROR_FALLBACK}`;
}

/** The same query with the callback's parameters removed. */
export function withoutMcpCallback(params: URLSearchParams): URLSearchParams {
	const next = new URLSearchParams(params);
	for (const k of MCP_CALLBACK_PARAMS) next.delete(k);
	return next;
}
