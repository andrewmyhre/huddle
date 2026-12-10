import { describe, expect, it } from 'vitest';
import { branchName } from './workflowBranch';

describe('branchName (IMM-3181)', () => {
	it('names a branch, a nested one, the root and a path it does not know', () => {
		expect(branchName('9.0')).toBe('Branch 1 (split 10)');
		expect(branchName('4.1/9.0')).toBe('Branch 1 (split 10) in branch 2 (split 5)');
		expect(branchName('')).toBe('');
		expect(branchName('x')).toBe('x');
	});
});
