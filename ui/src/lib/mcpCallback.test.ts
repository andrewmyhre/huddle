import { describe, expect, it } from 'vitest';
import { MCP_ERROR_FALLBACK, MCP_ERROR_TEXT, mcpCallbackText, parseMcpCallback, withoutMcpCallback } from './mcpCallback';

const q = (s: string) => new URLSearchParams(s);

describe('parseMcpCallback', () => {
	it('is null without the flag, and for a value it does not know', () => {
		expect(parseMcpCallback(q('edit=p&tab=mcp'))).toBeNull();
		expect(parseMcpCallback(q('mcp_result=maybe'))).toBeNull();
	});

	it('reads a success with its server', () => {
		expect(parseMcpCallback(q('mcp_result=connected&mcp_server=monarch&mcp_error=denied'))).toEqual({
			result: 'connected',
			server: 'monarch',
			error: ''
		});
	});

	it('reads an error with its code', () => {
		expect(parseMcpCallback(q('mcp_result=error&mcp_server=monarch&mcp_error=denied'))).toEqual({
			result: 'error',
			server: 'monarch',
			error: 'denied'
		});
	});

	it('drops a server name that is not a valid name, so a crafted link cannot put words on the page', () => {
		expect(parseMcpCallback(q('mcp_result=connected&mcp_server=%3Cb%3Ehi'))?.server).toBe('');
		expect(parseMcpCallback(q('mcp_result=connected&mcp_server=' + 'a'.repeat(21)))?.server).toBe('');
	});
});

describe('mcpCallbackText', () => {
	it('says Connected, naming the server', () => {
		expect(mcpCallbackText({ result: 'connected', server: 'monarch', error: '' })).toBe('Connected monarch.');
		expect(mcpCallbackText({ result: 'connected', server: '', error: '' })).toBe('Connected.');
	});

	it('maps each known code to its fixed text and anything else to the fallback', () => {
		for (const [code, text] of Object.entries(MCP_ERROR_TEXT)) {
			expect(mcpCallbackText({ result: 'error', server: 'monarch', error: code })).toBe(`Could not connect monarch: ${text}`);
		}
		const t = mcpCallbackText({ result: 'error', server: 'monarch', error: '<script>alert(1)</script>' });
		expect(t).toBe(`Could not connect monarch: ${MCP_ERROR_FALLBACK}`);
		expect(mcpCallbackText({ result: 'error', server: '', error: 'toString' })).toBe(`Could not connect: ${MCP_ERROR_FALLBACK}`);
	});
});

describe('withoutMcpCallback', () => {
	it('removes only the callback parameters', () => {
		expect(withoutMcpCallback(q('edit=p&tab=mcp&mcp_result=error&mcp_server=m&mcp_error=x')).toString()).toBe('edit=p&tab=mcp');
	});
});
