import { describe, expect, it } from 'vitest';
import { limitsSummary, parseQuantity, validateResourceLimits } from './resourceLimits';

const l = (memory_limit = '', memory_request = '', cpu_limit = '') => ({ memory_limit, memory_request, cpu_limit });

describe('validateResourceLimits', () => {
	it('accepts empty fields and quantities within the ceilings', () => {
		expect(validateResourceLimits(l())).toBeNull();
		expect(validateResourceLimits(l('8Gi', '1Gi', '4'))).toBeNull();
		expect(validateResourceLimits(l('', '512Mi', '1500m'))).toBeNull();
	});
	it('refuses 9Gi and abc', () => {
		expect(validateResourceLimits(l('9Gi'))).toMatch(/over the most allowed, 8Gi/);
		expect(validateResourceLimits(l('abc'))).toMatch(/not a Kubernetes quantity/);
		expect(validateResourceLimits(l('', '', '5'))).toMatch(/over the most allowed, 4/);
		expect(validateResourceLimits(l('', '', 'abc'))).toMatch(/CPU limit/);
		expect(validateResourceLimits(l('0'))).toMatch(/more than zero/);
	});
	it('refuses a request over the limit, with 2Gi as the default limit', () => {
		expect(validateResourceLimits(l('1Gi', '2Gi'))).toMatch(/over the memory limit/);
		expect(validateResourceLimits(l('', '3Gi'))).toMatch(/2Gi when none is set/);
	});
});

describe('parseQuantity and limitsSummary', () => {
	it('parses suffixes', () => {
		expect(parseQuantity('1500m')).toBeCloseTo(1.5);
		expect(parseQuantity('1Ki')).toBe(1024);
		expect(parseQuantity('1x')).toBeNull();
	});
	it('summarises what is set', () => {
		expect(limitsSummary({ memory_limit: '4Gi', memory_request: '', cpu_limit: '2' })).toBe('4Gi / 2 CPU');
		expect(limitsSummary({ memory_limit: '', memory_request: '', cpu_limit: '' })).toBe('');
	});
});
