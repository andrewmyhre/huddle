import { describe, expect, it } from 'vitest';
import { branchName } from './workflowBranch';

describe('branchName (IMM-3181)', () => {
	it('names a branch, a nested one, the root and a path it does not know', () => {
		expect(branchName('9.0')).toBe('Branch 1 of split 10');
		expect(branchName('4.1/9.0')).toBe('Branch 1 of split 10 in branch 2 of split 5');
		const names: Record<number, string> = { 9: 'Review', 4: 'Plan' };
		expect(branchName('4.1/9.0', (q) => names[q])).toBe('Branch 1 of Review in branch 2 of Plan');
		expect(branchName('')).toBe('');
		expect(branchName('x')).toBe('x');
	});
});
