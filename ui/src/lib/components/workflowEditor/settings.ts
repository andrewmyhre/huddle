/**
 * IMM-3243: a prompt step's skill, profile and pod limits in the new editor, checked as the server checks them
 * (server/workflow_steps.go cleanStepSkill and cleanStepProfile, harness/runtime/resources.go through
 * $lib/api/resourceLimits). The server stays the authority: a limit over the install's ceiling is its 422.
 */
import { limitsSummary, validateResourceLimits, type ResourceLimits } from '$lib/api/resourceLimits';
import { NO_SETTINGS, type StepSettings } from './flow';

/** The server's skills.ValidateName: 1 to 64 lowercase letters, digits and single hyphens, none at either end. */
const NAME = /^[a-z0-9]+(-[a-z0-9]+)*$/;
export const validStepName = (name: string): boolean => name.length <= 64 && NAME.test(name);

/** The server's 422 for a skill or profile name it refuses, word for word. */
export const SKILL_NAME_RULE = 'skill must be a skill name: 1 to 64 lowercase letters, digits and single hyphens, or empty for none';
export const PROFILE_NAME_RULE = 'profile must be a profile name: 1 to 64 lowercase letters, digits and single hyphens, or empty for the project default';

/** The warning when a step names both: the server saves it, but a profiled session is offered no skills, so its run fails. */
export const SKILL_AND_PROFILE =
	'A step with both a profile and a skill fails when it runs: a profiled session is offered no skills. Clear one of them.';

/** The settings trimmed, as the server stores them. */
export const trimSettings = (s: StepSettings): StepSettings => ({
	skill: s.skill.trim(),
	profile: s.profile.trim(),
	memory_limit: s.memory_limit.trim(),
	memory_request: s.memory_request.trim(),
	cpu_limit: s.cpu_limit.trim()
});

/** The first problem with a step's settings in the person's words, or null. `ceiling` is the install's, when readable. */
export function settingsProblem(s: StepSettings, ceiling?: ResourceLimits | null): string | null {
	const t = trimSettings(s);
	if (t.skill !== '' && !validStepName(t.skill)) return 'A skill name is 1 to 64 lowercase letters, digits and single hyphens.';
	if (t.profile !== '' && !validStepName(t.profile)) return 'A profile name is 1 to 64 lowercase letters, digits and single hyphens.';
	return validateResourceLimits(t, ceiling);
}

/** Whether any setting is set. */
export const hasSettings = (s: StepSettings | undefined): boolean => !!s && Object.values(trimSettings(s)).some((v) => v !== '');

/** The card's one-line summary, such as "skill: review · 4Gi / 2 CPU", or '' when nothing is set. */
export function settingsSummary(s: StepSettings | undefined): string {
	const t = trimSettings({ ...NO_SETTINGS, ...(s ?? {}) });
	return [t.skill && `skill: ${t.skill}`, t.profile && `profile: ${t.profile}`, limitsSummary(t)].filter((x) => !!x).join(' · ');
}

/** IMM-3243: one picker's names as NamePicker takes them. */
export type NameState = { names: string[]; complete: boolean; status: 'loading' | 'ready' | 'unknown' | 'error' };

/**
 * IMM-3243: what the page gives a step's Settings panel through the STEP_OPTIONS context: the skill and profile names
 * (loaded once, when a panel first asks) and the install's resource ceiling when this person may read it. Without it
 * (a card on its own) the pickers offer None and Other only.
 */
export interface StepOptions {
	skills: () => NameState;
	profiles: () => NameState;
	ceiling: () => ResourceLimits | null;
	load: () => void;
}

export const STEP_OPTIONS = Symbol('IMM-3243 step options');

export const NO_NAMES: NameState = { names: [], complete: false, status: 'unknown' };
