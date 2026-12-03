import type { ParamMatcher } from '@sveltejs/kit';
import { SETTINGS_SEGMENTS } from '$lib/settingsTabs';

/** `/settings/<tab>`: only the Settings pages' own segments, so any other path falls through to the not-found page. */
export const match: ParamMatcher = (param) => SETTINGS_SEGMENTS.includes(param);
