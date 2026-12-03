import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import PermissionPrompt from './PermissionPrompt.svelte';
import { ApiError, type LabPermissionRequest } from '$lib/api';
import type { PermissionRequestedJSON, PermissionResolution } from '$lib/agentEvent';

afterEach(cleanup);

const request: PermissionRequestedJSON = {
	request_id: 'r1',
	tool_call_id: 'c1',
	tool_name: 'Bash',
	input_json: '{"command":"npm test"}',
	input_truncated: false
};

const opt = (id: string, rule: string) => ({ suggestion_id: id, tool_name: 'Bash', rule_content: rule, rule: `Bash(${rule})` });

function live(over: Partial<LabPermissionRequest> = {}): LabPermissionRequest {
	return {
		request_id: 'r1',
		tool_call_id: 'c1',
		tool_name: 'Bash',
		input_json: '{"command":"npm test"}',
		input_truncated: false,
		answered: false,
		suggestions: [],
		always_allow: [opt('', 'npm test')],
		...over
	};
}

describe('Always allow on a pending prompt (IMM-2417)', () => {
	it('offers it beside Allow and Deny, shows the rule before storing, and sends the chosen option', async () => {
		const alwaysAllow = vi.fn().mockResolvedValue(undefined);
		render(PermissionPrompt, { request, live: live(), answer: vi.fn(), alwaysAllow });
		const button = screen.getByRole('button', { name: 'Always allow' });
		expect(screen.getByRole('button', { name: 'Allow' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Deny' })).toBeTruthy();

		await fireEvent.click(button);
		// The rule is on screen, and nothing is sent yet.
		expect(screen.getByText('Bash(npm test)')).toBeTruthy();
		expect(alwaysAllow).not.toHaveBeenCalled();

		await fireEvent.click(screen.getByRole('button', { name: 'Allow and store rule' }));
		await waitFor(() => expect(alwaysAllow).toHaveBeenCalledWith('r1', ''));
	});

	it('lets the person pick between several suggestions', async () => {
		const alwaysAllow = vi.fn().mockResolvedValue(undefined);
		render(PermissionPrompt, {
			request,
			live: live({ always_allow: [opt('s0', 'npm test:*'), opt('s1', 'npm run build')] }),
			alwaysAllow
		});
		await fireEvent.click(screen.getByRole('button', { name: 'Always allow' }));
		await fireEvent.click(screen.getByRole('radio', { name: 'Bash(npm run build)' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Allow and store rule' }));
		await waitFor(() => expect(alwaysAllow).toHaveBeenCalledWith('r1', 's1'));
	});

	it('offers "every call to <tool>" after the narrower rule, which stays the default (IMM-2904)', async () => {
		const alwaysAllow = vi.fn().mockResolvedValue(undefined);
		const whole = { suggestion_id: 'whole-tool', tool_name: 'Bash', rule_content: '', rule: 'Bash' };
		render(PermissionPrompt, { request, live: live({ always_allow: [opt('s0', 'npm test'), whole] }), alwaysAllow });
		await fireEvent.click(screen.getByRole('button', { name: 'Always allow' }));
		const radios = screen.getAllByRole('radio') as HTMLInputElement[];
		expect(radios.map((r) => r.value)).toEqual(['s0', 'whole-tool']);
		expect(radios[0].checked).toBe(true);
		expect(screen.queryByTestId('whole-tool-scope')).toBeNull();
		await fireEvent.click(screen.getByRole('radio', { name: /every call to Bash/ }));
		expect(screen.getByTestId('whole-tool-scope').textContent).toMatch(/every call to Bash runs without asking/);
		await fireEvent.click(screen.getByRole('button', { name: 'Allow and store rule' }));
		await waitFor(() => expect(alwaysAllow).toHaveBeenCalledWith('r1', 'whole-tool'));
	});

	it('lists the rules of a compound call together and says each is stored as its own rule (IMM-2580)', async () => {
		const alwaysAllow = vi.fn().mockResolvedValue(undefined);
		const compound = {
			suggestion_id: 'compound',
			tool_name: 'Bash',
			rule_content: '',
			rule: 'Bash(git status:*), Bash(git diff:*)',
			rules: [
				{ tool_name: 'Bash', rule_content: 'git status:*', rule: 'Bash(git status:*)' },
				{ tool_name: 'Bash', rule_content: 'git diff:*', rule: 'Bash(git diff:*)' }
			]
		};
		render(PermissionPrompt, { request, live: live({ always_allow: [compound] }), alwaysAllow });
		await fireEvent.click(screen.getByRole('button', { name: 'Always allow' }));
		expect(screen.getByText('Bash(git status:*), Bash(git diff:*)')).toBeTruthy();
		expect(screen.getByTestId('compound-rules').textContent).toMatch(/2 commands/);
		await fireEvent.click(screen.getByRole('button', { name: 'Allow and store rule' }));
		await waitFor(() => expect(alwaysAllow).toHaveBeenCalledWith('r1', 'compound'));
		cleanup();
		// A single-rule option shows no such note.
		render(PermissionPrompt, { request, live: live(), alwaysAllow: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'Always allow' }));
		expect(screen.queryByTestId('compound-rules')).toBeNull();
	});

	it('says a domain rule covers every port and scheme of the host', async () => {
		const o = { suggestion_id: '', tool_name: 'WebFetch', rule_content: 'domain:example.com', rule: 'WebFetch(domain:example.com)' };
		render(PermissionPrompt, { request, live: live({ tool_name: 'WebFetch', always_allow: [o] }), alwaysAllow: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'Always allow' }));
		expect(screen.getByTestId('domain-scope').textContent).toMatch(/port and scheme/);
		cleanup();
		render(PermissionPrompt, { request, live: live(), alwaysAllow: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'Always allow' }));
		expect(screen.queryByTestId('domain-scope')).toBeNull();
	});

	it('says an MCP tool rule is one tool that then runs unasked with the connector\'s access (IMM-2678)', async () => {
		const o = { suggestion_id: '', tool_name: 'mcp__monarch__list_accounts', rule_content: '', rule: 'mcp__monarch__list_accounts' };
		render(PermissionPrompt, { request, live: live({ tool_name: 'mcp__monarch__list_accounts', always_allow: [o] }), alwaysAllow: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'Always allow' }));
		expect(screen.getByTestId('mcp-scope').textContent).toMatch(/one tool of an MCP server.*without asking.*Other tools of the server still ask/s);
		cleanup();
		render(PermissionPrompt, { request, live: live(), alwaysAllow: vi.fn() });
		await fireEvent.click(screen.getByRole('button', { name: 'Always allow' }));
		expect(screen.queryByTestId('mcp-scope')).toBeNull();
	});

	it('cancel sends nothing', async () => {
		const alwaysAllow = vi.fn();
		render(PermissionPrompt, { request, live: live(), alwaysAllow });
		await fireEvent.click(screen.getByRole('button', { name: 'Always allow' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(alwaysAllow).not.toHaveBeenCalled();
		expect(screen.getByRole('button', { name: 'Always allow' })).toBeTruthy();
	});

	it('is not offered when the server lists no option, or the page gives no handler', () => {
		const { unmount } = render(PermissionPrompt, { request, live: live({ always_allow: [] }), alwaysAllow: vi.fn() });
		expect(screen.queryByRole('button', { name: 'Always allow' })).toBeNull();
		unmount();
		render(PermissionPrompt, { request, live: live() });
		expect(screen.queryByRole('button', { name: 'Always allow' })).toBeNull();
	});

	it('is not offered once answered or resolved', () => {
		const { unmount } = render(PermissionPrompt, { request, live: live({ answered: true }), alwaysAllow: vi.fn() });
		expect(screen.queryByRole('button', { name: 'Always allow' })).toBeNull();
		unmount();
		const resolution: PermissionResolution = { outcome: 'allowed', answeredBy: 'person', answerer: 'u', rule: '' };
		render(PermissionPrompt, { request, live: live(), resolution, alwaysAllow: vi.fn() });
		expect(screen.queryByRole('button', { name: 'Always allow' })).toBeNull();
	});

	it('says why a refusal was refused', async () => {
		const alwaysAllow = vi.fn().mockRejectedValue(new ApiError(403, 'POST x'));
		render(PermissionPrompt, { request, live: live(), alwaysAllow });
		await fireEvent.click(screen.getByRole('button', { name: 'Always allow' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Allow and store rule' }));
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission');
	});
});

describe('A call a project rule allowed', () => {
	it('names the rule in the collapsed row too, and says "a rule" when the rule is unknown', () => {
		const named: PermissionResolution = { outcome: 'allowed', answeredBy: 'rule', answerer: '', rule: 'Bash(npm test)' };
		const { container, unmount } = render(PermissionPrompt, { request, resolution: named });
		expect(container.querySelector('.short')?.textContent).toBe('Allowed by rule Bash(npm test)');
		unmount();
		const bare: PermissionResolution = { ...named, rule: '' };
		const second = render(PermissionPrompt, { request, resolution: bare });
		expect(second.container.querySelector('.short')?.textContent).toBe('Allowed by a rule');
	});

	it('shows the rule that allowed it', async () => {
		const resolution: PermissionResolution = { outcome: 'allowed', answeredBy: 'rule', answerer: '', rule: 'Bash(npm test:*)' };
		render(PermissionPrompt, { request, resolution });
		// Resolved prompts are one collapsed row until opened (IMM-2416).
		await fireEvent.click(screen.getByRole('button', { expanded: false }));
		expect(screen.getByText(/Allowed by rule Bash\(npm test:\*\)\./)).toBeTruthy();
	});
});

describe('A prompt Auto mode allowed (IMM-2581)', () => {
	const auto: PermissionResolution = { outcome: 'allowed', answeredBy: 'auto', answerer: '' };

	it('reads as one row naming Auto mode, and opens to the full line', async () => {
		render(PermissionPrompt, { request, resolution: auto });
		const fold = screen.getByRole('button', { name: /Bash/ });
		expect(fold.textContent).toContain('Allowed by Auto mode');
		await fireEvent.click(fold);
		expect(screen.getByText('Allowed by Auto mode.')).toBeTruthy();
		// Nothing to answer.
		expect(screen.queryByRole('button', { name: 'Allow' })).toBeNull();
	});
});

describe('A prompt Auto-accept edits allowed (IMM-2579)', () => {
	const edits: PermissionResolution = { outcome: 'allowed', answeredBy: 'auto_edits', answerer: '' };

	it('reads as one row naming Auto-accept edits, and opens to the full line', async () => {
		render(PermissionPrompt, { request, resolution: edits });
		const fold = screen.getByRole('button', { name: /Bash/ });
		expect(fold.textContent).toContain('Allowed by Auto-accept edits');
		await fireEvent.click(fold);
		expect(screen.getByText('Allowed by Auto-accept edits.')).toBeTruthy();
	});
});
