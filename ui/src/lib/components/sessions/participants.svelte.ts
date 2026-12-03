import {
	ApiError,
	inviteParticipant,
	leaveSession,
	listParticipants,
	listProjectMembers,
	bindOrganizationRole,
	problemText,
	removeParticipant,
	type ApiClient,
	type Participant,
	type ParticipantYou
} from '$lib/api';
import type { MentionCandidate } from '$lib/mentions';

/** The calls the Participants tab makes, so a test can stand in for the server. */
export type ParticipantsApi = {
	list: typeof listParticipants;
	members: typeof listProjectMembers;
	invite: typeof inviteParticipant;
	remove: typeof removeParticipant;
	leave: typeof leaveSession;
	/** Adds a person to the project first (IMM-2739); the real call when a fake leaves it out. */
	bind?: typeof bindOrganizationRole;
};

const REAL: ParticipantsApi = { list: listParticipants, members: listProjectMembers, invite: inviteParticipant, remove: removeParticipant, leave: leaveSession };

/** Who the tab's person rows are, in the order the server gives them: the owner, the joined, the invited. */
export type Row = Participant;

const NOBODY: ParticipantYou = { state: '', can_invite: false, can_manage: false };

function failure(e: unknown, what: string): string {
	if (e instanceof ApiError) {
		const text = problemText(e.problem);
		if (text !== '') return text;
		return e.status === 403 ? `You may not ${what}.` : `Could not ${what} (${e.status}).`;
	}
	return `Could not ${what}.`;
}

/**
 * The state of one session's Participants tab (IMM-2607): who is in it, what the caller may do about it, and the
 * project members who could be invited. The server decides every right (`you`); this only shows the controls it
 * allows and says what happened. One per open session; `destroy` ends its reads.
 */
export class ParticipantsController {
	participants: Participant[] = $state([]);
	you: ParticipantYou = $state(NOBODY);
	/** The ids of the project's members (the picker's source); empty until the picker is first opened. */
	members: string[] = $state([]);
	loaded = $state(false);
	/** A read failed: the list may be missing or stale. */
	loadError = $state('');
	/** The last action's failure, shown with the list. */
	actionError = $state('');
	/** What the last action did, for the live region. */
	notice = $state('');
	/** An invite, removal or leave is in flight. */
	busy = $state(false);
	membersError = $state('');
	membersLoaded = $state(false);

	private seq = 0;
	private destroyed = false;

	constructor(
		private readonly projectID: string,
		private readonly sessionID: string,
		private readonly client?: ApiClient,
		private readonly api: ParticipantsApi = REAL
	) {}

	/** The people in the session, for the tab's badge: the owner and those who joined. An invitation is not yet a person in it. */
	get count(): number {
		return this.participants.filter((p) => p.state === 'joined').length;
	}

	/** Project members the picker offers: everyone not already in the session or invited to it. */
	get candidates(): string[] {
		const inSession = new Set(this.participants.map((p) => p.user_id));
		return this.members.filter((id) => !inSession.has(id));
	}

	private membersAsking = false;

	/**
	 * Read the project's members for the @ suggestions, once: a read in flight or done is not repeated. A failed read is
	 * retried by the next call (the next `@`), and `membersError` says so meanwhile; the session's own people still show.
	 * The route answers at most 200 people, so a larger project's suggestions are the first 200 by id.
	 */
	ensureMembers(): void {
		if (this.membersLoaded || this.membersAsking) return;
		this.membersAsking = true;
		void this.loadMembers().finally(() => (this.membersAsking = false));
	}

	/**
	 * Who an `@` may offer (IMM-2608): the session's joined and invited people first, then the project's other members,
	 * who the server invites when the message goes. Not the caller, who is dropped server-side. `nameOf` gives the name
	 * to write after the @, or undefined for someone not named yet: a person with no name to type is not offered.
	 */
	mentionCandidates(meID: string | undefined, nameOf: (id: string) => string | undefined): MentionCandidate[] {
		const out: MentionCandidate[] = [];
		const seen = new Set<string>(meID ? [meID] : []);
		const add = (id: string, state: MentionCandidate['state']) => {
			if (seen.has(id)) return;
			seen.add(id);
			const name = nameOf(id)?.trim();
			if (name) out.push({ id, name, state });
		};
		for (const p of this.participants) add(p.user_id, p.state === 'invited' ? 'invited' : 'joined');
		for (const id of this.members) add(id, 'none');
		return out;
	}

	/** Read the people again. A slow earlier read never overwrites a later one. */
	async load(): Promise<void> {
		const n = ++this.seq;
		try {
			const got = await this.api.list(this.client, this.projectID, this.sessionID);
			if (this.destroyed || n !== this.seq) return;
			this.participants = got.participants;
			this.you = got.you;
			this.loadError = '';
			this.loaded = true;
		} catch (e) {
			if (this.destroyed || n !== this.seq) return;
			this.loadError = failure(e, 'read the participants');
			this.loaded = true;
		}
	}

	/** Read the project's members, once per open picker. */
	async loadMembers(): Promise<void> {
		this.membersError = '';
		try {
			const got = await this.api.members(this.client, this.projectID);
			if (this.destroyed) return;
			this.members = got;
			this.membersLoaded = true;
		} catch (e) {
			if (this.destroyed) return;
			this.membersError = failure(e, 'read the project members');
		}
	}

	private async act(run: () => Promise<void>, done: string, what: string): Promise<boolean> {
		if (this.busy) return false;
		this.busy = true;
		this.actionError = '';
		this.notice = '';
		try {
			await run();
			if (this.destroyed) return true;
			this.notice = done;
			await this.load();
			return true;
		} catch (e) {
			if (!this.destroyed) {
				this.actionError = failure(e, what);
				// A refusal usually means the list moved under us: show what is true now.
				void this.load();
			}
			return false;
		} finally {
			this.busy = false;
		}
	}

	/**
	 * The organization to add a person to the project in, set when the session's project is in a personal organization
	 * (IMM-2739), where a person can be invited to a session only after they are members of its project. Left empty
	 * everywhere else, so the Participants tab offers only the project's existing members.
	 */
	addToProjectIn = $state('');

	/**
	 * Add a person who is not yet a project member as a Contributor, then invite them to the session: the two existing
	 * calls, in that order, because the session's invite route takes project members only. If the second call fails the
	 * person stays a member, and the message says so.
	 */
	async addAndInvite(subject: string): Promise<boolean> {
		const id = subject.trim();
		if (id === '' || this.addToProjectIn === '') return false;
		const bind = this.api.bind ?? bindOrganizationRole;
		const added = await this.act(async () => void (await bind(this.client, this.addToProjectIn, { subject: id, role: 'Contributor', project: this.projectID })), `Added ${id} to the project as Contributor.`, 'add them to the project');
		if (!added) return false;
		this.membersLoaded = false;
		const invited = await this.invite(id, id);
		if (!invited) this.actionError = `${id} is now a Contributor in the project, but could not be invited to this session: ${this.actionError}`;
		return invited;
	}

	/** Invite a member; `name` is for the confirmation. */
	invite(id: string, name: string): Promise<boolean> {
		return this.act(async () => void (await this.api.invite(this.client, this.projectID, this.sessionID, id)), `Invited ${name}.`, 'invite');
	}

	/** Remove a participant, or cancel their invitation. */
	remove(p: Participant, name: string): Promise<boolean> {
		const cancel = p.state === 'invited';
		return this.act(
			() => this.api.remove(this.client, this.projectID, this.sessionID, p.user_id),
			cancel ? `Cancelled the invitation to ${name}.` : `Removed ${name}.`,
			cancel ? 'cancel the invitation' : 'remove the participant'
		);
	}

	/** The caller leaves the session. */
	leave(): Promise<boolean> {
		return this.act(() => this.api.leave(this.client, this.projectID, this.sessionID), 'You left the session.', 'leave the session');
	}

	/**
	 * Whether the caller may remove row p: the starter or a manager, or a joined participant cancelling an invitation
	 * they made. The server checks the same: someone who has left no longer may, and would get a 403.
	 */
	canRemove(p: Participant, meID?: string): boolean {
		if (p.role === 'owner' || p.user_id === meID) return false;
		if (this.you.can_manage) return true;
		return this.you.state === 'joined' && p.state === 'invited' && !!meID && p.invited_by === meID;
	}

	/** Whether the caller may leave: a joined participant who did not start it. */
	canLeave(meID?: string): boolean {
		return !!meID && this.participants.some((p) => p.user_id === meID && p.role === 'participant' && p.state === 'joined');
	}

	destroy(): void {
		this.destroyed = true;
	}
}
