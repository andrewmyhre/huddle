/**
 * The brief notice shown when the working organization changes without the person choosing it in the switcher
 * (IMM-2796, nav review R6): a deep link, or opening a session or project of another organization. A polite status
 * (the toast region in ShellServices) that goes by itself.
 */
export const ORG_NOTICE_MS = 6000;

class OrgNotice {
	message = $state<string | null>(null);
	#timer: ReturnType<typeof setTimeout> | undefined;

	show(message: string): void {
		this.message = message;
		clearTimeout(this.#timer);
		this.#timer = setTimeout(() => this.clear(), ORG_NOTICE_MS);
	}

	clear(): void {
		clearTimeout(this.#timer);
		this.message = null;
	}
}

export const orgNotice = new OrgNotice();
