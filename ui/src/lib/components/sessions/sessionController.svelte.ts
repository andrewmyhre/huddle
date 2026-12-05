import { inputSupportOf } from '$lib/modelInput';
import {
	listProjectProviders,
	listProjectImages,
	listSessionPage,
	createSession,
	getSession,
	listSessionEvents,
	listSessionEventsBefore,
	sendSessionMessage,
	stopSession,
	resumeSession,
	restartSession,
	changeSessionModel,
	changeSessionImage,
	cancelTurn,
	compactSession,
	dismissSessionAgent,
	answerPermission,
	alwaysAllowPermission,
	setSessionPermissionMode,
	renameSession,
	answerQuestion,
	problemText,
	ApiError,
	createApiClient,
	API_PREFIX,
	type ApiClient,
	type LabAgent,
	type LabEvent,
	type Session,
	type CreateSessionInput,
	type DisplaySettings,
	type MessageOptions,
	type PermissionAnswer,
	type PermissionMode,
	type PermissionModeChange,
	type ProjectProviderChoice,
	type ProjectSubscriptionChoice,
	type ProjectImage,
	type SessionStatusFilter,
	type ProjectProviderChoices,
	type QuestionReply
} from '$lib/api';
import {
	EVENTS_PAGE,
	HISTORY_STRETCH_CAP,
	HISTORY_WINDOW_SECONDS,
	POLL_MS,
	describe,
	live,
	stopFailureText,
	newConv,
	resumable,
	reopenable,
	restartable,
	runningTurnID,
	takesMessages,
	trimHeld,
	sessionProviderLabel,
	type Conv
} from './sessionState';
import { goalBody, goalProblems } from '$lib/api/goal';
import { NO_TEMPERATURE, parseOptions, splitOptionErrors, temperatureRefusal, type OptionErrors } from './sessionOptions';
import { dropDraft, followUpKey, loadDraft, loadDraftMentions, newSessionKey, saveDraft } from '$lib/drafts';
import { AttachmentTray } from './attachmentTray.svelte';
import { QueuedRequests } from './queuedRequests.svelte';
import { SessionEventStream, applyMessageDelta, streamSupported } from './eventStream';
import { liveMentions, mentionFailure, type Mention } from '$lib/mentions';

function hidden(): boolean {
	return typeof document !== 'undefined' && document.hidden;
}

/** The provider select's value for one of the caller's subscriptions: `subscription:<id>` (IMM-2959). */
export const SUBSCRIPTION_PREFIX = 'subscription:';

/** Polling backs off after errors: POLL_MS, doubled per failure in a row, up to this. */
export const POLL_MAX_MS = 30000;
/** How long "Stopping" holds after the server accepted a Stop if the turn has not ended (IMM-2590), in ms. */
export const STOP_GRACE_MS = 15000;
/** A Date header reading this close to the held offset is its jitter, not a clock that moved (IMM-2590), in ms. */
export const CLOCK_JITTER_MS = 1500;
/**
 * How often an open session that is not live (idle, interrupted, stopped, failed) is read again (IMM-3074). Its
 * stream has ended and the server holds none for it, so without this read what the server does on its own (a goal
 * notice, the prompt it sends for a goal, another person's message, which resumes the run) never shows until a reload.
 */
export const IDLE_WATCH_MS = 3000;
/** After the stream is given up (or ended), polling runs this long before the stream is tried again. */
export const STREAM_RETRY_AFTER_MS = 30000;
/**
 * Streamed events are applied in batches (IMM-2823): each append re-derives the thread, so one per event made a
 * backlog (a phone waking after hours replays every event since) cost a full derivation per event. The first event
 * of a batch waits at most this long, in ms.
 */
export const STREAM_BATCH_MS = 100;
/** A batch this large is applied at once rather than waiting for its timer (a backlog, or a throttled hidden tab). */
export const STREAM_BATCH_MAX = 500;
/** A draft is saved this long after the last keystroke (IMM-2596). */
const DRAFT_SAVE_MS = 400;

/** The tree without one agent and what hangs below it (a dismissed agent, IMM-2625). */
function withoutAgent(roots: LabAgent[], id: string): LabAgent[] {
	return roots.filter((a) => a.id !== id).map((a) => ({ ...a, children: withoutAgent(a.children ?? [], id) }));
}

/** Sessions per page of the saved list (IMM-2406). */
const LIST_PAGE = 50;

/** Why the saved list could not be read. 403 is a real state (only owners and members hold Session: Read). */
function listFailure(e: unknown): string {
	return e instanceof ApiError && e.status === 403
		? "You do not have permission to view this project's sessions."
		: "Could not load this project's sessions. Please try again.";
}

/**
 * The state and the poll chain of one project's Sessions screen
 * (IMM-2399). The components read its fields and call its methods; it holds no
 * markup. The API has no push, so the open session is polled every
 * POLL_MS (1 second) while it is live. A poll carries the generation it was started in, and
 * a replaced or closed session (or a destroyed screen) neither writes nor
 * schedules another.
 */
export class SessionController {
	// The project's saved sessions: the pages loaded so far, filtered by
	// statusFilter ('' is every status), with the cursor to the next page (IMM-2406).
	loading = $state(true);
	listError: string | null = $state(null);
	/** A reload or filter change that failed: the rows shown stay, and this says why (IMM-2406). */
	refreshError: string | null = $state(null);
	saved: Session[] = $state([]);
	statusFilter: SessionStatusFilter | '' = $state('');
	/** The cursor of the page after `saved`; null when the list is complete. */
	nextCursor: string | null = $state(null);
	loadingMore = $state(false);
	moreError: string | null = $state(null);
	// Bumped by each request for the first page, so a slow response for an
	// earlier filter cannot replace the list of a later one.
	private listSeq = 0;

	// The session being configured.
	/** What the project may use (GET .../providers): its organization's providers, narrowed by the project, with the usable models of each. */
	providers: ProjectProviderChoice[] = $state([]);
	providerID = $state('');
	/**
	 * The caller's own Claude subscriptions a launch here may use (IMM-2959), listed with the providers. Empty when there
	 * are none, or the project only allows providers that are not Anthropic's (the server leaves them out then).
	 */
	subscriptions: ProjectSubscriptionChoice[] = $state([]);
	/** The subscription chosen in the provider select, or '' when a provider is: a create sends one or the other. */
	subscriptionID = $state('');
	/**
	 * The images the project allows (GET .../images, IMM-2484), the default
	 * first. Empty when they could not be read: the picker is hidden and the
	 * create sends no image_id, so the server runs the default.
	 */
	images: ProjectImage[] = $state([]);
	/** The chosen image: the project's default to start with. */
	imageID = $state('');
	model = $state('');
	title = $state('');
	// The first message and the follow-up are accessors over private state so each keystroke schedules a save of the
	// draft (IMM-2596); the clears the controller itself makes (a send, closing a session) go to the state directly.
	private _firstMessage = $state('');
	get firstMessage(): string {
		return this._firstMessage;
	}
	set firstMessage(v: string) {
		this._firstMessage = v;
		this.queueDraft('new');
	}
	// Per-turn options (IMM-2403), as typed: empty means not sent.
	temperature = $state('');
	outputSchema = $state('');
	// An optional goal for the new session (IMM-3059), as typed: sent as `goal` only when the objective is filled.
	goalObjective = $state('');
	goalCriteria = $state('');
	goalErrors: { objective?: string; criteria?: string } = $state({});
	optionErrors: OptionErrors = $state({});
	starting = $state(false);
	runError: string | null = $state(null);

	// The open session.
	session: Conv | null = $state(null);
	private _followUp = $state('');
	get followUp(): string {
		return this._followUp;
	}
	set followUp(v: string) {
		this._followUp = v;
		this.queueDraft('follow');
	}
	private draftTimers: Partial<Record<'new' | 'follow', { timer: ReturnType<typeof setTimeout>; key: string | null }>> = {};
	/**
	 * A send in flight: its text. The box is empty while the send runs (its answer must not be saved as a draft,
	 * IMM-2898), so the in-flight text stands in for what a close or a page-away saves (it is restored if the
	 * send is refused).
	 */
	private followSend: { sent: string; key: string | null } | null = null;
	/** The people picked from the @ suggestions (IMM-2608); sent as the message's mentions while their `@name` is in the text. */
	followMentions: Mention[] = $state([]);
	/** Every name the @ could offer, so a longer name typed after a picked one takes the mention from it. */
	mentionNames: string[] = [];
	/** Called after a follow-up that mentioned someone is accepted, so the session's people are read again (they may be invited now). */
	onMentioned?: () => void;
	followTemperature = $state('');
	followSchema = $state('');
	followOptionErrors: OptionErrors = $state({});
	sending = $state(false);
	followError: string | null = $state(null);
	/** A stop of the open session is being sent, from its History row (IMM-2491), until the server answers. */
	stopping = $state(false);
	/** The listed sessions a stop is being sent for (IMM-2491), until the server answers. */
	stoppingIDs: string[] = $state([]);
	/** Why a listed session's stop failed, by id (IMM-2491); shown under its row. */
	stopErrors: Record<string, string> = $state({});
	/**
	 * The turn a Stop was sent for (IMM-2452), until that turn ends (IMM-2590: not just until the server answers, so
	 * "Stopping" lasts as long as the turn does) or STOP_GRACE_MS pass; empty otherwise.
	 */
	cancellingTurn = $state('');
	cancelError: string | null = $state(null);
	// The turn `cancelError` was raised for: the failure belongs to it and is not shown for a later turn (IMM-2590).
	private cancelErrorTurn = '';
	private cancelTimer: ReturnType<typeof setTimeout> | null = null;
	/** The failed Stop's message while the turn it was for still runs; a later turn starts clean (IMM-2590). */
	get cancelFailure(): string | null {
		return this.cancelError !== null && runningTurnID(this.session) === this.cancelErrorTurn ? this.cancelError : null;
	}
	/** A Compact is being sent (IMM-2455), until the server answers. */
	compacting = $state(false);
	compactError: string | null = $state(null);
	/** Why the last Dismiss in the Agents dialog failed, or null (IMM-2625). */
	dismissError: string | null = $state(null);
	// The signed-in user's display settings (IMM-2013); null means the defaults (Lifecycle off). Held here so
	// it survives Back and Open, as it did when the screen was one component.
	display: DisplaySettings | null = $state(null);

	private timer: ReturnType<typeof setTimeout> | null = null;
	// Bumped whenever the open session is replaced or closed, so a poll for the
	// old one neither writes nor schedules another.
	private generation = 0;
	// A poll chain is running for the open session: a timer is pending or a refresh is in flight.
	private polling = false;
	/** The idle watch (IMM-3074) is armed: its timer runs, or is held back while the tab is hidden. */
	private watching = false;
	/** A read was refused with 401 or 403: the idle watch stops. */
	private denied = false;
	private readonly onVisible = () => {
		if (hidden() || !this.watching || this.destroyed || !this.session) return;
		this.poll(this.generation);
	};
	// Bumped by every request to open a session, so a slow start cannot
	// replace one opened after it was asked for.
	private opening = 0;
	// The saved list showed the open session as live: reload it once it ends.
	private listStale = false;
	private destroyed = false;
	// The open session's event stream (IMM-2408); null while polling is the only feed.
	private stream: SessionEventStream | null = null;
	// No stream is opened before this time: it was given up or ended.
	private streamRetryAt = 0;
	// Polling failures in a row, for the backoff.
	private failures = 0;
	// State frames applied from the stream so far (IMM-2648): a REST read that started before one is dropped.
	private frames = 0;
	// A refresh is in flight (poll has run past its timer).
	private inFlight = false;
	// A re-read was asked for while one was in flight.
	private rerun = false;
	private kickTimer: ReturnType<typeof setTimeout> | null = null;
	// Streamed events not applied yet, and the timer that applies them as one batch (IMM-2823).
	private streamed: LabEvent[] = [];
	private batchTimer: ReturnType<typeof setTimeout> | null = null;
	// URL navigation (IMM-2401), set by the shell; null keeps opening purely local.
	nav: { opened: (id: string) => void; list: () => void } | null = null;
	/** A session named by the URL is being fetched. */
	fetching = $state(false);
	/** The Chat tab is looking for the project's open session (IMM-2412). */
	picking = $state(false);
	/** Why the open session could not be looked up; the composer shows meanwhile. */
	pickError: string | null = $state(null);
	/** The URL's session: not found (404 or no access), or why it could not be read. */
	openError: { id: string; notFound: boolean; message: string } | null = $state(null);
	private readonly client: ApiClient | undefined;
	// The queue flags of the open session's queued messages (IMM-2404).
	private readonly queued: QueuedRequests;
	/** The pending attachments of the new-session form and of the follow-up box (IMM-2433). */
	readonly newTray: AttachmentTray;
	readonly followTray: AttachmentTray;

	constructor(
		private readonly projectID: string,
		private readonly organization?: string,
		private readonly userID?: string
	) {
		if (typeof document !== 'undefined') document.addEventListener('visibilitychange', this.onVisible);
		// One client for the controller's life: the route remounts the screen per project.
		this.client = organization ? createApiClient({ organization }) : undefined;
		this.queued = new QueuedRequests(this.client);
		this.newTray = new AttachmentTray(projectID);
		this.followTray = new AttachmentTray(projectID);
		// The new-session form's unsent text for this user and project (IMM-2596).
		this._firstMessage = loadDraft(this.newKey());
	}

	private newKey(): string | null {
		return newSessionKey(this.userID, this.projectID);
	}
	private followKey(id: string): string | null {
		return followUpKey(this.userID, id);
	}

	/** Save the draft shortly after the last keystroke; the key is fixed now, so a later switch cannot redirect it. */
	private queueDraft(which: 'new' | 'follow') {
		const key = which === 'new' ? this.newKey() : this.session ? this.followKey(this.session.id) : null;
		if (key === null) return;
		const old = this.draftTimers[which];
		if (old) clearTimeout(old.timer);
		this.draftTimers[which] = { key, timer: setTimeout(() => this.flushDraft(which), DRAFT_SAVE_MS) };
	}

	/**
	 * Save the text for the draft. A pending timer carries the key the save was queued under; the text is what
	 * the caller holds (the box, or the in-flight send's text), not what the box holds now. A send cancels its
	 * own timer before it awaits, so a close or a page-away with an explicit text saves it even with no timer
	 * left (IMM-2898: a send's answer used to come back after the timer, which then saved the text the send
	 * was about to clear).
	 */
	private flushDraft(which: 'new' | 'follow', text?: string) {
		const pending = this.draftTimers[which];
		const key = pending?.key ?? (which === 'new' ? this.newKey() : this.session ? this.followKey(this.session.id) : null);
		if (key === null) return;
		if (pending) {
			clearTimeout(pending.timer);
			delete this.draftTimers[which];
		}
		const body = text ?? (which === 'new' ? this._firstMessage : this._followUp);
		// The follow-up box keeps who was picked from the @ list, so a restored draft still mentions them (IMM-2951).
		saveDraft(key, body, Date.now(), which === 'follow' ? liveMentions(body, this.followMentions, this.mentionNames) : []);
	}

	private cancelDraft(which: 'new' | 'follow') {
		const pending = this.draftTimers[which];
		if (pending) clearTimeout(pending.timer);
		delete this.draftTimers[which];
	}

	/** The text a close or a page-away saves for the follow-up box: the box, or the in-flight send's text (see `followSend`). */
	private followDraftText(): string {
		// Only for the session the send went from: after a switch the box belongs to another session's draft.
		const here = this.session ? this.followKey(this.session.id) : null;
		if (this.followSend && this.followSend.key === here && this._followUp === '') return this.followSend.sent;
		return this.draftTimers['follow'] && this._followUp.trim() === '' ? '' : this._followUp;
	}

	/** Save any draft whose save is still waiting: on leaving a session, closing the form or the page going away. */
	flushDrafts = () => {
		this.flushDraft('new', this.draftTimers['new'] && this._firstMessage.trim() === '' ? '' : this._firstMessage);
		this.flushDraft('follow', this.followDraftText());
	};

	// Getters, not $derived: the trays are made in the constructor, after the fields are initialised.
	get canStart(): boolean {
		return (
			!this.starting &&
			!this.newTray.busy &&
			this.firstMessage.trim() !== '' &&
			(this.providerID !== '' || this.subscriptionID !== '') &&
			this.model.trim() !== ''
		);
	}
	/** Whether the new-session form offers an image: only when the project allows more than one (IMM-2484). */
	get choosesImage(): boolean {
		return this.images.length > 1;
	}

	/** An allowed image by id, for naming a session's image; undefined once it is no longer allowed. */
	imageOf(id: string | undefined): ProjectImage | undefined {
		return id ? this.images.find((i) => i.id === id) : undefined;
	}
	followOpen = $derived((takesMessages(this.session) || resumable(this.session)) && !this.stopping);
	get canFollowUp(): boolean {
		return this.followOpen && !this.sending && !this.followTray.busy && this.followUp.trim() !== '';
	}

	/** Why the chosen provider takes no temperature, or null (IMM-2403). */
	temperatureRefusal = $derived(this.subscriptionID !== '' ? NO_TEMPERATURE : temperatureRefusal(this.providerOf(this.providerID)));
	/** The same for the open session's provider, found by name; null when it is not among the choices. */
	followTemperatureRefusal = $derived(
		temperatureRefusal(this.providers.find((p) => p.name === this.session?.session.provider_name))
	);
	/** What the chosen model takes as input (IMM-2718), for the new-session composer's note. */
	newInputSupport = $derived(inputSupportOf(this.providerOf(this.providerID), this.model.trim()));
	/** The same for the open session's model, its provider found by name. */
	followInputSupport = $derived(
		inputSupportOf(
			this.providers.find((p) => p.name === this.session?.session.provider_name),
			this.session?.session.model ?? ''
		)
	);
	/** The client of the session's organization, for the queue actions. */
	get apiClient(): ApiClient | undefined {
		return this.client;
	}

	/** The queue row (with the server's action flags) of message n of session id. */
	requestOf(id: string, n: number) {
		return this.queued.of(id, n);
	}

	/** Read the open session's queue flags again, after an action. */
	reloadRequests = async () => {
		if (this.session) await this.queued.reload(this.session.id);
	};

	/** The chosen subscription, or undefined when a provider is chosen. */
	get chosenSubscription(): ProjectSubscriptionChoice | undefined {
		return this.subscriptionID ? this.subscriptions.find((x) => x.id === this.subscriptionID) : undefined;
	}

	/** The value of the provider select: a provider's id, or `subscription:<id>` for one of the caller's subscriptions. */
	get providerChoice(): string {
		return this.subscriptionID ? `${SUBSCRIPTION_PREFIX}${this.subscriptionID}` : this.providerID;
	}

	/** The models of the current choice: a subscription's Claude models, else the provider's. */
	get newModels(): string[] {
		return this.chosenSubscription?.models ?? this.modelsOf(this.providerID);
	}

	/** Pick from the provider select: a provider or one of the caller's subscriptions. */
	chooseProvider(value: string, preferred?: string) {
		if (value.startsWith(SUBSCRIPTION_PREFIX)) this.changeSubscription(value.slice(SUBSCRIPTION_PREFIX.length), preferred);
		else this.changeProvider(value, preferred);
	}

	/** Choose a subscription (IMM-2959): no provider, and the model narrows to its Claude models. */
	changeSubscription(id: string, preferred?: string) {
		const sub = this.subscriptions.find((x) => x.id === id);
		if (!sub) return;
		this.subscriptionID = id;
		this.providerID = '';
		this.model = preferred && sub.models.includes(preferred) ? preferred : (sub.models[0] ?? '');
	}

	/** What a session runs on, for display (IMM-2959): see sessionProviderLabel. */
	providerLabel(session: { provider_name: string; subscription_id?: string }): string {
		return sessionProviderLabel(this.subscriptions, session);
	}

	providerOf(id: string): ProjectProviderChoice | undefined {
		return this.providers.find((p) => p.id === id);
	}

	/**
	 * The models the project may use on a provider, exactly. An empty list
	 * means the upstream could not be listed right now: the model is then
	 * free text, and the API checks it.
	 */
	modelsOf(id: string): string[] {
		return this.providerOf(id)?.models ?? [];
	}

	changeProvider(id: string, preferred?: string) {
		this.providerID = id;
		this.subscriptionID = '';
		const models = this.modelsOf(id);
		this.model = preferred && models.includes(preferred) ? preferred : (models[0] ?? '');
	}

	/**
	 * Read the saved list again from its first page, with the current filter,
	 * keeping as many rows as were shown (IMM-2406): a reload after a
	 * session ends does not drop the pages a reader loaded. A failure
	 * keeps the rows shown and sets refreshError.
	 */
	async loadSaved() {
		await this.readWindow(this.saved.length);
	}

	/**
	 * Show one status only (or every status with ''), from the first page
	 * (IMM-2406). A failed change keeps the previous rows and goes back to the
	 * previous status, so the control shows what the rows are.
	 */
	setStatusFilter = async (status: SessionStatusFilter | '') => {
		if (status === this.statusFilter) return;
		const previous = this.statusFilter;
		this.statusFilter = status;
		const ok = await this.readWindow(0);
		if (!ok && this.refreshError !== null && this.statusFilter === status) this.statusFilter = previous;
	};

	/** Append the next page of the saved list (IMM-2406). */
	loadMore = async () => {
		const cursor = this.nextCursor;
		if (cursor === null || this.loadingMore) return;
		const seq = this.listSeq;
		this.loadingMore = true;
		this.moreError = null;
		try {
			const page = await listSessionPage(this.client, this.projectID, {
				limit: LIST_PAGE,
				status: this.statusFilter || undefined,
				cursor
			});
			if (seq !== this.listSeq) return;
			this.saved = [...this.saved, ...page.sessions];
			this.nextCursor = page.next_cursor ?? null;
		} catch (e) {
			if (seq === this.listSeq) this.moreError = describe(e, 'Could not load more sessions. Please try again.');
		} finally {
			if (seq === this.listSeq) this.loadingMore = false;
		}
	};

	/**
	 * Read at least one page from the first, and more while fewer than `target`
	 * rows are held and the list goes on, then replace the saved rows with them.
	 * Returns false when the read failed or was superseded by a newer one (which
	 * then owns the list).
	 */
	private async readWindow(
		target: number,
		onError: (e: unknown) => void = (e) => (this.refreshError = listFailure(e))
	): Promise<boolean> {
		const seq = ++this.listSeq;
		// A page still loading belongs to the list this replaces: its answer is
		// dropped, so it must not leave Load more disabled.
		this.loadingMore = false;
		this.moreError = null;
		this.refreshError = null;
		const rows: Session[] = [];
		let next: string | null = null;
		try {
			do {
				const page = await listSessionPage(this.client, this.projectID, {
					limit: LIST_PAGE,
					status: this.statusFilter || undefined,
					cursor: next ?? undefined
				});
				if (seq !== this.listSeq) return false;
				rows.push(...page.sessions);
				next = page.next_cursor ?? null;
			} while (next !== null && rows.length < target);
		} catch (e) {
			if (seq !== this.listSeq) return false;
			onError(e);
			return false;
		}
		this.saved = rows;
		this.nextCursor = next;
		return true;
	}

	async load() {
		this.loading = true;
		this.listError = null;
		// The mount read goes through the same sequence as every other read of the
		// list, so a filter change made while it is in flight wins (IMM-2406).
		await this.readWindow(0, (e) => (this.listError = listFailure(e)));
		if (this.listError !== null) {
			this.loading = false;
			return;
		}
		try {
			const choices: ProjectProviderChoices = await listProjectProviders(this.client, this.projectID);
			this.providers = choices.providers;
			this.subscriptions = choices.subscriptions ?? [];
			// The caller's own default subscription (IMM-2959), when their setting is on, then the default of the
			// project, organization or install while it is still allowed, is the starting choice.
			const d = choices.default;
			const ds = choices.default_subscription ?? null;
			if (ds && this.subscriptions.some((x) => x.id === ds.subscription_id)) this.changeSubscription(ds.subscription_id, ds.model);
			else if (d && this.providerOf(d.provider_id)) this.changeProvider(d.provider_id, d.model);
			else if (this.providers[0]) this.changeProvider(this.providers[0].id);
			else if (this.subscriptions[0]) this.changeSubscription(this.subscriptions[0].id);
		} catch {
			// The composer is unusable without providers; the saved list still shows.
		}
		// Not awaited: the composer works without them (no picker, the server's default).
		void this.loadImages();
		this.loading = false;
	}

	/** Read the project's images for the picker and the header; a failure leaves none (no picker, the default runs). */
	async loadImages() {
		try {
			const got = await listProjectImages(this.client, this.projectID);
			if (this.destroyed) return;
			this.images = got.images;
			this.imageID = got.images.some((i) => i.id === got.default_image_id) ? got.default_image_id : (got.images[0]?.id ?? '');
		} catch {
			this.images = [];
			this.imageID = '';
		}
	}

	/** Stop polling for good: the screen is gone. */
	destroy() {
		this.flushDrafts();
		this.clearCancelTimer();
		this.destroyed = true;
		if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', this.onVisible);
		this.stopFeeds();
		this.newTray.destroy();
		this.followTray.destroy();
	}

	/**
	 * Files dropped on the chat (IMM-2433) start a new message with them attached: the follow-up box while the open
	 * session takes messages, else the new-session form (shown when no session is open, or the open
	 * one has ended). False when no composer is on screen to take them.
	 */
	dropFiles = (files: Iterable<File>, folders = 0): boolean => {
		if (this.loading || this.fetching || this.picking) return false;
		// The same conditions that disable the paperclip: a send or start in flight owns its tray.
		if (this.session !== null && this.followOpen) {
			if (this.sending) return false;
			this.followTray.add(files, folders);
		} else if (this.session === null || (!takesMessages(this.session) && !resumable(this.session))) {
			if (this.starting) return false;
			this.newTray.add(files, folders);
		} else return false;
		return true;
	};

	/** Cancel the poll timer, the debounce and the stream. */
	private stopFeeds() {
		if (this.timer) clearTimeout(this.timer);
		this.timer = null;
		if (this.kickTimer) clearTimeout(this.kickTimer);
		this.kickTimer = null;
		// Unapplied events are not lost: the cursor has not passed them, so the next read or stream brings them again.
		if (this.batchTimer) clearTimeout(this.batchTimer);
		this.batchTimer = null;
		this.streamed = [];
		this.stream?.close();
		this.stream = null;
		this.rerun = false;
	}

	/** Add events the cursor has not passed, in order, once (the stream and the REST page can overlap), then keep the held count bounded (IMM-2823). */
	private append(s: Conv, events: LabEvent[]) {
		for (const e of events) {
			if (e.seq <= s.afterSeq) continue;
			s.events.push(e);
			s.afterSeq = e.seq;
		}
		trimHeld(s);
	}

	private streamURL(s: Conv, afterSeq: number): string {
		const q = new URLSearchParams({ after_seq: String(afterSeq), state: 'true', delta: 'true' });
		if (this.organization) q.set('organization', this.organization);
		return `${API_PREFIX}/projects/${encodeURIComponent(this.projectID)}/sessions/${encodeURIComponent(s.id)}/events/stream?${q}`;
	}

	/** Open the stream for a live session when this browser can and it was not recently given up. */
	private openStream(s: Conv, gen: number) {
		if (this.stream || !streamSupported() || Date.now() < this.streamRetryAt) return;
		const current = () => !this.destroyed && gen === this.generation && this.session === s;
		// Apply the batch so far. Anything that moves the cursor or ends the stream applies it first, so no held event
		// lands behind a cursor that has passed it.
		const flush = () => {
			if (this.batchTimer) clearTimeout(this.batchTimer);
			this.batchTimer = null;
			const batch = this.streamed;
			this.streamed = [];
			if (batch.length > 0 && current()) this.append(s, batch);
		};
		// The version of the last messages frame applied (IMM-2658); 0 before the first.
		let messagesV = 0;
		const st = new SessionEventStream({
			url: (after) => this.streamURL(s, after),
			afterSeq: () => s.afterSeq,
			onEvent: (e) => {
				if (!current()) return;
				this.streamed.push(e);
				if (this.streamed.length >= STREAM_BATCH_MAX) flush();
				else this.batchTimer ??= setTimeout(flush, STREAM_BATCH_MS);
			},
			// The row, the messages and the queue arrive on the stream (IMM-2648), each when it changes, so a
			// healthy stream needs no timed re-read.
			onSession: ({ session, view }) => {
				if (!current()) return;
				this.frames++;
				s.session = session;
				s.view = view;
			},
			onMessages: (messages, v) => {
				if (!current()) return;
				this.frames++;
				s.messages = messages;
				messagesV = v ?? 0;
			},
			// Only what changed (IMM-2658). A gap in the versions means a frame was missed: the stream is reopened,
			// and its connect sends every message again.
			onMessagesDelta: (d) => {
				if (!current()) return;
				const r = applyMessageDelta(s.messages, messagesV, d);
				if (r === 'duplicate') return;
				if (r === 'gap') {
					this.stream?.resync();
					return;
				}
				this.frames++;
				s.messages = r.messages;
				messagesV = r.v;
			},
			onQueue: () => {
				if (current()) void this.queued.reload(s.id);
			},
			onSkipped: (seq) => {
				flush();
				if (current() && seq > s.afterSeq) s.afterSeq = seq;
			},
			onEnd: () => {
				if (!current()) return;
				flush();
				this.stream = null;
				// One final read of the row and messages; if the server still shows it
				// live, polling carries on until the stream is tried again.
				this.streamRetryAt = Date.now() + STREAM_RETRY_AFTER_MS;
				this.kick(gen, 0);
			},
			onDenied: () => {
				if (!current()) return;
				this.stopFeeds();
				this.polling = false;
				s.gone = true;
				s.error = 'Your sign-in has ended or you no longer have access to this session. Sign in again to continue.';
			},
			onGiveUp: () => {
				if (!current()) return;
				this.stream = null;
				this.streamRetryAt = Date.now() + STREAM_RETRY_AFTER_MS;
				this.kick(gen, 0);
			}
		});
		this.stream = st;
		st.start();
	}

	/** Read the session again soon (now when ms is 0), in place of the pending timer. */
	private kick(gen: number, ms: number) {
		if (this.destroyed || gen !== this.generation || !this.polling) return;
		if (this.kickTimer) clearTimeout(this.kickTimer);
		this.kickTimer = setTimeout(() => {
			this.kickTimer = null;
			if (this.destroyed || gen !== this.generation) return;
			if (this.inFlight) {
				this.rerun = true;
				return;
			}
			if (this.timer) clearTimeout(this.timer);
			this.timer = null;
			void this.poll(gen);
		}, ms);
	}

	/**
	 * The offset of the server's clock from this device's (IMM-2590). The Date header has whole seconds, so a
	 * new reading replaces the held one only when it differs by more than the header's own jitter: otherwise a
	 * clock that is right would tick back a second now and then.
	 */
	private noteServerTime(s: Conv, serverMs: number) {
		const offset = serverMs - Date.now();
		if (!s.clockKnown || Math.abs(offset - s.clockOffset) > CLOCK_JITTER_MS) {
			s.clockOffset = offset;
			s.clockKnown = true;
		}
	}

	/** Read the session's row, messages and live view, then every event after its cursor. */
	private async refresh(s: Conv, gen: number) {
		// A state frame that lands while this read is in flight is newer than its answer (IMM-2648).
		const stamp = this.frames;
		try {
			const d = await getSession(this.client, this.projectID, s.id, { onServerTime: (ms) => this.noteServerTime(s, ms) });
			if (this.destroyed || gen !== this.generation) return;
			if (this.frames === stamp) {
				s.session = d.session;
				s.messages = d.messages;
				s.view = d.view;
			}
			if (!s.historyLoaded) await this.readNewestStretch(s, d.session.last_seq);
			if (this.destroyed || gen !== this.generation) return;
			for (;;) {
				const page = await listSessionEvents(this.client, this.projectID, s.id, s.afterSeq, EVENTS_PAGE);
				// A poll for a replaced session, or after destroy, stops paging.
				if (this.destroyed || gen !== this.generation) return;
				// Only events after the cursor come back, so they are appended as they are.
				const moved = page.next_after_seq > s.afterSeq;
				this.append(s, page.events);
				s.afterSeq = Math.max(s.afterSeq, page.next_after_seq);
				if (!moved || (!page.has_more && page.events.length < EVENTS_PAGE)) break;
			}
			s.error = null;
		} catch (e) {
			if (e instanceof ApiError && e.status === 404) s.gone = true;
			if (e instanceof ApiError && (e.status === 401 || e.status === 403)) this.denied = true;
			s.error = describe(e, 'Could not read this session.');
		}
	}

	/**
	 * The first read of a session (IMM-2585): only its newest stretch of events, HISTORY_WINDOW_SECONDS back
	 * from its newest event, and the cursor placed at the newest seq (`last_seq`, from the same read) so the
	 * forward paging and the stream carry on from there. Older stretches come from loadOlder. A server that does
	 * not report `last_seq` has no backward read either, so the whole history is paged from the start as before.
	 */
	private async readNewestStretch(s: Conv, lastSeq: number | undefined) {
		if (lastSeq === undefined) {
			s.historyLoaded = true;
			return;
		}
		if (lastSeq > 0) {
			const page = await listSessionEventsBefore(this.client, this.projectID, s.id, lastSeq + 1, HISTORY_WINDOW_SECONDS, HISTORY_STRETCH_CAP);
			if (this.destroyed || this.session !== s) return;
			s.events.push(...page.events);
			s.hasOlder = page.has_older === true;
			s.windowStart = page.events[0]?.seq ?? 0;
		}
		s.afterSeq = lastSeq;
		s.historyLoaded = true;
	}

	/**
	 * Load the stretch before the oldest event held (IMM-2585), when the reader scrolls to the top: the events
	 * within HISTORY_WINDOW_SECONDS of the next older event (an idle gap is skipped, not walked), at most
	 * HISTORY_STRETCH_CAP, prepended. Resolves when the stretch is in, so the view can keep its place. A failure
	 * keeps what is shown and is reported in `olderError`; calling again retries.
	 */
	loadOlder = async (): Promise<void> => {
		const s = this.session;
		if (!s || !s.hasOlder || s.loadingOlder || !s.historyLoaded) return;
		if (s.events[0]?.seq === undefined) {
			s.hasOlder = false;
			return;
		}
		const gen = this.generation;
		s.loadingOlder = true;
		s.olderError = null;
		try {
			// The oldest held can be dropped while the read is out (trimHeld, IMM-2823): the page then ends before
			// what is held now and would leave a silent gap, so it is discarded and read once more from the new oldest.
			for (let attempt = 0; attempt < 2; attempt++) {
				const oldest = s.events[0].seq;
				const page = await listSessionEventsBefore(this.client, this.projectID, s.id, oldest, HISTORY_WINDOW_SECONDS, HISTORY_STRETCH_CAP);
				if (this.destroyed || gen !== this.generation || this.session !== s) return;
				if (s.events[0]?.seq !== oldest) continue;
				// Only events before the oldest held are taken, so a repeated or overlapping read never doubles a row.
				const older = page.events.filter((e) => e.seq < oldest);
				s.events.unshift(...older);
				// The reader asked for these: the bound grows by them, so the next trim keeps them (IMM-2823). A later
				// trim can still drop them once enough newer events arrive past the raised bound.
				s.eventCap = Math.max(s.eventCap, s.events.length);
				s.hasOlder = page.has_older === true && older.length > 0;
				return;
			}
			// Trimmed under both reads: nothing is prepended, older history still exists, and the next scroll up retries.
			s.hasOlder = true;
		} catch (e) {
			if (gen === this.generation && this.session === s) s.olderError = describe(e, 'Could not load earlier history. Please try again.');
		} finally {
			if (gen === this.generation && this.session === s) s.loadingOlder = false;
		}
	};

	private async poll(gen: number): Promise<void> {
		const s = this.session;
		if (!s || this.destroyed || gen !== this.generation) return;
		// A watch timer may still be pending when a send starts the chain: one chain only.
		if (this.timer) clearTimeout(this.timer);
		this.timer = null;
		this.watching = false;
		this.polling = true;
		if (live(s)) this.listStale = true;
		// Not awaited: a slow queue read must not hold up the session's own poll. A watch of an idle session
		// reads no queue; a run it finds opens a stream, whose connect frame carries the queue signal.
		if (live(s)) void this.queued.reload(s.id);
		this.inFlight = true;
		await this.refresh(s, gen);
		if (this.destroyed || gen !== this.generation) return;
		// Only a clean first read counts: after a failed one the history is still to come.
		// Set before the stream opens, so what the stream appends after it is new to the live region.
		if (!s.error) s.loaded = true;
		this.inFlight = false;
		if (this.rerun) {
			this.rerun = false;
			return this.poll(gen);
		}
		this.failures = s.error ? this.failures + 1 : 0;
		if (live(s)) {
			if (!s.error) this.openStream(s, gen);
			// A stream delivers the events, the row, the messages and the queue, so nothing is read on a timer
			// (IMM-2648); without one, or after a failed read, poll, backing off while reads fail.
			// A failed read is retried on the backoff even with a stream up: the stream does not repair it.
			if (!this.stream || s.error) {
				const delay = Math.min(POLL_MS * 2 ** Math.max(0, this.failures - 1), POLL_MAX_MS);
				this.timer = setTimeout(() => this.poll(gen), delay);
			}
		} else {
			this.stream?.close();
			this.stream = null;
			this.polling = false;
			if (this.listStale) {
				this.listStale = false;
				this.loadSaved();
			}
			// Keep watching (IMM-3074): the server starts runs and stores notices for an idle session on its own.
			// Not for a gone session, or one the server refused (401, 403: no global auth handler takes over here).
			if (!s.gone && !this.denied) {
				this.watching = true;
				// A hidden tab does not read; becoming visible reads at once (onVisible).
				if (!hidden()) {
					const delay = Math.min(IDLE_WATCH_MS * 2 ** Math.max(0, this.failures - 1), POLL_MAX_MS);
					this.timer = setTimeout(() => this.poll(gen), delay);
				}
			}
		}
	}

	closeSession = () => {
		// The draft is saved before the session goes: it is what the user comes back to (IMM-2596). While a send is
		// in flight the box is empty, so the draft stands in for its text (a later failure restores it from the box).
		this.flushDraft('follow', this.followDraftText());
		if (!this.sending) this.followSend = null;
		this.generation++;
		this.polling = false;
		this.watching = false;
		this.denied = false;
		this.inFlight = false;
		this.failures = 0;
		this.streamRetryAt = 0;
		this.stopFeeds();
		this.session = null;
		this.queued.clear();
		this._followUp = '';
		this.followMentions = [];
		this.followTemperature = '';
		this.followSchema = '';
		this.followOptionErrors = {};
		this.followError = null;
		this.clearCancelTimer();
		this.cancellingTurn = '';
		this.cancelError = null;
		this.cancelErrorTurn = '';
		this.compacting = false;
		this.compactError = null;
		this.dismissError = null;
		// A send in flight owns its files (the server may be reading them now): leave them staged.
		if (this.sending) this.followTray.clear();
		else this.followTray.discard();
	};

	openSession = (conv: Session) => {
		this.opening++;
		this.closeSession();
		this.session = newConv(conv);
		const key = this.followKey(conv.id);
		this._followUp = loadDraft(key);
		// Only those whose `@name` is still in the text, the rule for a mention edited after it was picked.
		this.followMentions = liveMentions(this._followUp, loadDraftMentions(key), this.mentionNames);
		this.poll(this.generation);
	};

	/** Back to the list: the list URL when the shell navigates, else just close. */
	back = () => {
		if (this.nav) this.nav.list();
		else this.closeSession();
	};

	/**
	 * The Chat tab at the project's own path (IMM-2412): open the project's most
	 * recently updated open session (running or idle, among those the
	 * caller may read, which is what the list returns), or leave the composer
	 * when there is none. The URL is not changed. `picking` is true from the
	 * call until the answer, so the screen shows a loading state, not the composer.
	 */
	pickOpen = async () => {
		this.openError = null;
		this.pickError = null;
		const ticket = ++this.opening;
		this.fetching = false;
		// Nothing is in view yet; with a thread already open the look-up runs silently.
		this.picking = this.session === null;
		try {
			// One status per read. The list is ordered updated_at DESC, id (the IMM-2406 keyset), so
			// limit=1 is the most recently updated row of that status.
			// queued (IMM-2413) is open too: its next turn waits for a provider slot.
			const [running, queued, idle] = await Promise.all(
				(['running', 'queued', 'idle'] as const).map((status) => listSessionPage(this.client, this.projectID, { limit: 1, status }))
			);
			if (this.destroyed || ticket !== this.opening) return;
			const best = [...running.sessions, ...queued.sessions, ...idle.sessions].reduce<Session | null>(
				(a, c) => (a === null || Date.parse(c.updated_at) > Date.parse(a.updated_at) ? c : a),
				null
			);
			this.picking = false;
			if (best === null) {
				if (this.session) this.closeSession();
			} else if (this.session?.id !== best.id) {
				this.openSession(best);
			}
		} catch (e) {
			if (this.destroyed || ticket !== this.opening) return;
			this.picking = false;
			if (this.session) this.closeSession();
			this.pickError = listFailure(e);
		}
	};

	/**
	 * The Chat tab asked for a new session (`?new=1`, IMM-2412): drop the
	 * open one from view (it is not stopped) and show the composer, with no
	 * look-up of the open session, so it is not picked again.
	 */
	startFresh = () => {
		this.opening++;
		this.fetching = false;
		this.picking = false;
		this.openError = null;
		this.pickError = null;
		if (this.session) this.closeSession();
	};

	/** Make the open session the URL's: open it by id, or close when the URL is the list. */
	sync = async (id: string | undefined) => {
		this.openError = null;
		this.pickError = null;
		this.picking = false;
		if (!id) {
			this.opening++;
			this.fetching = false;
			if (this.session) this.closeSession();
			return;
		}
		if (this.session?.id === id) return;
		const ticket = ++this.opening;
		this.fetching = true;
		try {
			const d = await getSession(this.client, this.projectID, id);
			if (this.destroyed || ticket !== this.opening) return;
			this.fetching = false;
			this.openSession(d.session);
		} catch (e) {
			if (this.destroyed || ticket !== this.opening) return;
			this.fetching = false;
			this.closeSession();
			// 400 and 422: a malformed id is refused before the handler (format uuid).
			const notFound = e instanceof ApiError && (e.status === 404 || e.status === 400 || e.status === 422);
			const forbidden = e instanceof ApiError && e.status === 403;
			this.openError = {
				id,
				notFound,
				message: notFound
					? 'This session was not found, or you do not have access to it.'
					: forbidden
						? "You do not have permission to view this project's sessions."
						: describe(e, 'Could not load this session. Please try again.')
			};
		}
	};

	start = async () => {
		if (!this.canStart) return;
		const parsed = parseOptions(this.temperatureRefusal ? '' : this.temperature, this.outputSchema);
		this.optionErrors = parsed.errors;
		if (Object.keys(parsed.errors).length > 0) return;
		const wantsGoal = this.goalObjective.trim() !== '' || this.goalCriteria.trim() !== '';
		this.goalErrors = wantsGoal ? goalProblems(this.goalObjective, this.goalCriteria) : {};
		if (Object.keys(this.goalErrors).length > 0) return;
		this.starting = true;
		this.runError = null;
		const ticket = ++this.opening;
		// A subscription is sent as subscription_id and no provider_id (IMM-2959).
		const input: CreateSessionInput = {
			message: this.firstMessage,
			...(this.subscriptionID ? { subscription_id: this.subscriptionID } : { provider_id: this.providerID }),
			model: this.model.trim()
		};
		const attached = this.newTray.body();
		if (attached.length > 0) input.attachments = attached;
		if (this.title.trim() !== '') input.title = this.title.trim();
		// Sent only when there was a choice to make (loadImages then always set imageID):
		// with one image, or none read, the server's default is the answer.
		if (this.choosesImage) input.image_id = this.imageID;
		Object.assign(input, parsed.options);
		if (wantsGoal) input.goal = goalBody(this.goalObjective, this.goalCriteria);
		try {
			const conv = await createSession(this.client, this.projectID, input);
			this.cancelDraft('new');
			dropDraft(this.newKey(), input.message);
			this._firstMessage = '';
			this.newTray.clear();
			this.title = '';
			this.temperature = '';
			this.outputSchema = '';
			this.goalObjective = '';
			this.goalCriteria = '';
			// A session opened while this one was starting wins; this one is in the saved list.
			if (!this.destroyed && ticket === this.opening) {
				this.openSession(conv);
				this.nav?.opened(conv.id);
			}
			await this.loadSaved();
		} catch (e) {
			// The chosen image is no longer allowed (removed since the picker was read):
			// read the images again so the picker drops it and falls back to the default.
			if (refusesImage(e)) void this.loadImages();
			const split = splitOptionErrors(e);
			this.optionErrors = split.fields;
			this.runError =
				split.rest !== null
					? split.rest || null
					: describe(e, 'Could not start the session. Please try again.');
		} finally {
			this.starting = false;
		}
	};

	sendFollowUp = async () => {
		const s = this.session;
		if (!s || !this.canFollowUp) return;
		const parsed = parseOptions(this.followTemperatureRefusal ? '' : this.followTemperature, this.followSchema);
		this.followOptionErrors = parsed.errors;
		if (Object.keys(parsed.errors).length > 0) return;
		this.sending = true;
		this.followError = null;
		const gen = this.generation;
		const sent = this.followUp;
		// The message goes out as `sent`; the box shows the next message being typed, and its save is queued on
		// that text, so a timer that was waiting on `sent` cannot put it back in the draft (IMM-2898). A refusal
		// restores it below.
		this._followUp = '';
		this.cancelDraft('follow');
		this.followSend = { sent, key: this.followKey(s.id) };
		const attached = this.followTray.body();
		const live = liveMentions(sent, this.followMentions, this.mentionNames);
		const mentions = live.map((m) => m.id);
		// The options argument is passed only when something is set.
		const optionArgs: [MessageOptions] | [] =
			Object.keys(parsed.options).length > 0 || attached.length > 0 || mentions.length > 0
				? [{ ...parsed.options, ...(attached.length > 0 ? { attachments: attached } : {}), ...(mentions.length > 0 ? { mentions } : {}) }]
				: [];
		try {
			const m = await sendSessionMessage(this.client, this.projectID, s.id, sent, ...optionArgs);
			// Sent: the draft goes, also when the user has left the session since (it was saved on leaving).
			// The box is already empty, so this drops a draft that was saved before the send, keeping any typed since.
			this.followSend = null;
			dropDraft(this.followKey(s.id), sent);
			if (gen !== this.generation) return;
			s.messages = [...s.messages, m];
			this.followMentions = [];
			this.followTray.clear();
			if (mentions.length > 0) this.onMentioned?.();
			this.followTemperature = '';
			this.followSchema = '';
			// A turn is in flight now, this one or the one it joined (a
			// resume relaunches the harness first): poll until it ends so the
			// reply shows up.
			// A queued session stays queued (its next turn still waits for a
			// provider slot, IMM-2413) until the next read says otherwise.
			if (s.session.status !== 'queued') s.session = { ...s.session, status: 'running' };
			if (!this.polling) this.poll(gen);
		} catch (e) {
			if (gen !== this.generation) {
				// The user left the session since: its text goes back to that session's own draft (not the box,
				// which now belongs to another session), keeping anything saved there since.
				const key = this.followKey(s.id);
				const kept = loadDraft(key);
				const whole = kept !== '' && kept !== sent ? kept + '\n' + sent : sent;
				saveDraft(key, whole, Date.now(), liveMentions(whole, [...loadDraftMentions(key), ...live]));
				this.followSend = null;
				return;
			}
			const split = splitOptionErrors(e);
			this.followOptionErrors = split.fields;
			const refused = mentionFailure(e, live);
			// The text is what the box shows again: it was cleared when the send went out, and its save is queued.
			this._followUp = this._followUp === '' ? sent : this._followUp + '\n' + sent;
			this.followSend = null;
			this.cancelDraft('follow');
			this.queueDraft('follow');
			if (refused) {
				// The draft and the picks stay, so the person can remove the mention and send again.
				this.followError = refused;
			} else if (split.rest !== null) {
				this.followError = split.rest || null;
			} else if (e instanceof ApiError && e.status === 409) {
				// Not an error page: the session is busy for a moment (it is
				// moving between servers or states), or it has ended under us.
				this.followError = /try again/.test(problemText(e.problem))
					? 'The session is busy for a moment. Please try again.'
					: 'This session can no longer take messages.';
			} else {
				this.followError = describe(e, 'Could not send that message. Please try again.');
			}
		} finally {
			this.sending = false;
		}
	};

	/**
	 * Stop one of the listed sessions (IMM-2491: Stop moved from the open
	 * session to its row in History). Offered for a row listed running,
	 * queued or idle: the server stops a run in flight, and marks a stored idle
	 * one with no run stopped, so it cannot be resumed. The row takes the answer;
	 * if it is the open session, so does the thread, and the next poll reads
	 * the last events, then stops and reloads the saved list.
	 */
	stop = async (c: Session) => {
		const open = this.session && this.session.id === c.id ? this.session : null;
		if (this.stoppingIDs.includes(c.id) || open?.view?.stopping) return;
		this.stoppingIDs = [...this.stoppingIDs, c.id];
		this.stopErrors = Object.fromEntries(Object.entries(this.stopErrors).filter(([id]) => id !== c.id));
		if (open) this.stopping = true;
		// Closing or replacing the session replaces `session`, so identity says whether it is still the open one.
		const current = () => !!open && this.session === open;
		try {
			const d = await stopSession(this.client, this.projectID, c.id);
			this.saved = this.saved.map((x) => (x.id === c.id ? d.session : x));
			if (current()) {
				open!.session = d.session;
				open!.messages = d.messages;
				open!.view = d.view;
			}
		} catch (e) {
			const text = stopFailureText(e);
			this.stopErrors = { ...this.stopErrors, [c.id]: text };
		} finally {
			this.stoppingIDs = this.stoppingIDs.filter((id) => id !== c.id);
			if (open) this.stopping = false;
		}
	};

	/** A Resume or Restart of the open session is under way (IMM-2641). */
	reopening = $state(false);
	restarting = $state(false);
	/** Why the last Resume or Restart failed; null otherwise. */
	resumeError: string | null = $state(null);
	restartError: string | null = $state(null);

	/**
	 * Take what a Resume or Restart answered as the open session's state (IMM-2641): the row, the messages and
	 * the live view. Without it the session keeps its old (stopped) copy, which no poll refreshes, and the composer
	 * stays disabled until a reload.
	 */
	private adopt(s: Conv, d: { session: Session; messages: Conv['messages']; view: Conv['view'] }) {
		if (this.session !== s) return;
		s.session = d.session;
		s.messages = d.messages;
		s.view = d.view;
		this.listStale = true;
		this.loadSaved();
	}

	/**
	 * Read the open session again now (IMM-2641), for a change made elsewhere on it, such as a stopped session
	 * reopened from History while it is open: a stopped one is not polled, so its copy would stay stopped.
	 */
	reread = () => {
		if (!this.session) return;
		if (this.inFlight) {
			this.rerun = true;
			return;
		}
		// A live session with a stream has no timer to wait for (IMM-2648), so read now rather than flag a rerun.
		if (this.timer) clearTimeout(this.timer);
		this.timer = null;
		void this.poll(this.generation);
	};

	/**
	 * Resume the open stopped session (IMM-2641), the in-view action: the server reopens it idle, the answer is
	 * applied to the open session so the composer enables at once, and the next message relaunches the harness.
	 */
	resume = async () => {
		const s = this.session;
		if (!s || this.reopening || !reopenable(s)) return;
		this.reopening = true;
		this.resumeError = null;
		try {
			const d = await resumeSession(this.client, this.projectID, s.id);
			this.adopt(s, d);
		} catch (e) {
			if (this.session === s) this.resumeError = e instanceof ApiError && e.status === 409 ? problemText(e.problem) || 'This session cannot be resumed.' : describe(e, 'Could not resume the session. Please try again.');
		} finally {
			this.reopening = false;
		}
	};

	/**
	 * Restart the open session (IMM-2641): the harness ends and the session goes idle, keeping its history
	 * and permission mode; the next message launches it with the current secrets and settings. The caller confirms
	 * first when a turn is running.
	 */
	restart = async () => {
		const s = this.session;
		if (!s || this.restarting || !restartable(s)) return;
		this.restarting = true;
		this.restartError = null;
		try {
			const d = await restartSession(this.client, this.projectID, s.id);
			this.adopt(s, d);
		} catch (e) {
			if (this.session === s) this.restartError = describe(e, 'Could not restart the session. Please try again.');
		} finally {
			this.restarting = false;
		}
	};

	/** A model change of the open session is under way (IMM-2716). */
	changingModel = $state(false);
	/** Why the last model change failed; null otherwise. */
	modelError: string | null = $state(null);

	/** The provider and model pairs the project allows, for the Change model picker (IMM-2716). */
	modelChoices = () => listProjectProviders(this.client, this.projectID);

	/**
	 * Change the open session's model (IMM-2716): the server restarts a running session onto the choice, keeping
	 * its history and permission mode, or stores it for the next launch; the answer is applied to the open
	 * session. Returns whether it succeeded. The caller confirms first when a turn is running.
	 */
	changeModel = async (providerID: string, model: string): Promise<boolean> => this.applyModel({ provider_id: providerID, model });

	/**
	 * Switch the open session onto one of the caller's own Claude subscriptions (IMM-2968), with one of its models.
	 * The server restarts it there with its history, and only the owner of an idle session may; there is no way
	 * back to a provider. Returns whether it succeeded.
	 */
	switchToSubscription = async (subscriptionID: string, model: string): Promise<boolean> =>
		this.applyModel({ subscription_id: subscriptionID, model });

	private async applyModel(choice: { provider_id?: string; model: string; subscription_id?: string }): Promise<boolean> {
		const s = this.session;
		if (!s || this.changingModel) return false;
		this.changingModel = true;
		this.modelError = null;
		try {
			const d = await changeSessionModel(this.client, this.projectID, s.id, choice);
			this.adopt(s, d);
			return true;
		} catch (e) {
			if (this.session === s)
				this.modelError =
					e instanceof ApiError && [409, 422].includes(e.status)
						? problemText(e.problem) || 'The model could not be changed.'
						: describe(e, 'Could not change the model. Please try again.');
			return false;
		} finally {
			this.changingModel = false;
		}
	}

	/** An image change of the open session is under way (IMM-2780). */
	changingImage = $state(false);
	/** Why the last image change failed; null otherwise. */
	imageError: string | null = $state(null);

	/** The images the project allows now, for the Change image picker (IMM-2780). */
	imageChoices = () => listProjectImages(this.client, this.projectID);

	/**
	 * Change the open session's image (IMM-2780), as changeModel does the model: the server restarts a running
	 * session onto it, keeping its history and permission mode, or stores it for the next launch; the answer is
	 * applied to the open session. Returns whether it succeeded. The caller confirms first when a turn is running.
	 */
	changeImage = async (imageID: string): Promise<boolean> => {
		const s = this.session;
		if (!s || this.changingImage) return false;
		this.changingImage = true;
		this.imageError = null;
		try {
			const d = await changeSessionImage(this.client, this.projectID, s.id, imageID);
			this.adopt(s, d);
			return true;
		} catch (e) {
			if (this.session === s)
				this.imageError =
					e instanceof ApiError && [409, 422].includes(e.status)
						? problemText(e.problem) || 'The image could not be changed.'
						: describe(e, 'Could not change the image. Please try again.');
			return false;
		} finally {
			this.changingImage = false;
		}
	};

	/**
	 * Compact the open session's context now (IMM-2455). The server asks
	 * the harness, the compaction events follow on the stream and the next
	 * read's context shows the new fill (and compacting until it is over). A
	 * 409 means it was not idle (or not running), a 501 that its harness
	 * cannot compact on request.
	 */
	compact = async () => {
		const s = this.session;
		if (!s || this.compacting) return;
		this.compacting = true;
		this.compactError = null;
		const gen = this.generation;
		try {
			await compactSession(this.client, this.projectID, s.id);
			if (gen !== this.generation) return;
			// Compacting until a read says it is over; the poll reads the events and the new fill.
			s.session = { ...s.session, compacting: true };
			if (!this.polling) this.poll(gen);
		} catch (e) {
			if (gen !== this.generation) return;
			this.compactError =
				e instanceof ApiError && e.status === 409
					? describe(e, 'The session is busy; compact it once it is idle.')
					: e instanceof ApiError && e.status === 501
						? "This session's agent cannot compact its context on request."
						: describe(e, 'Could not compact the session. Please try again.');
		} finally {
			if (gen === this.generation) this.compacting = false;
		}
	};

	/**
	 * Dismiss a failed sub-agent from the Agents dialog for good (IMM-2625).
	 * The server retires it from the live view, so a read shows it gone, and the
	 * dialog drops it at once. A 404 means it was gone already, which is the
	 * wanted state too; a 409 that something below it still runs.
	 */
	dismissAgent = async (agentID: string) => {
		const s = this.session;
		if (!s) return;
		this.dismissError = null;
		const gen = this.generation;
		try {
			await dismissSessionAgent(this.client, this.projectID, s.id, agentID);
		} catch (e) {
			if (gen !== this.generation) return;
			if (!(e instanceof ApiError && e.status === 404)) {
				this.dismissError =
					e instanceof ApiError && e.status === 409
						? describe(e, 'That agent cannot be dismissed while an agent below it runs.')
						: describe(e, 'Could not dismiss the agent. Please try again.');
				return;
			}
		}
		if (gen !== this.generation || !s.view) return;
		s.view = { ...s.view, roots: withoutAgent(s.view.roots, agentID) };
	};

	/**
	 * Cancel the turn the agent is running (IMM-2452), keeping the
	 * session: the server asks the harness to cut it, and the next poll
	 * reads it completed as cancelled. Sent with the turn's id, so a second
	 * press cannot cancel the turn that runs after it. A 409 means the turn
	 * had ended already, a 501 that the harness cannot cancel a turn.
	 */
	private clearCancelTimer() {
		if (this.cancelTimer !== null) clearTimeout(this.cancelTimer);
		this.cancelTimer = null;
	}

	cancelTurn = async () => {
		const s = this.session;
		const turn = runningTurnID(s);
		if (!s || !turn || this.cancellingTurn === turn) return;
		this.cancellingTurn = turn;
		this.cancelError = null;
		const gen = this.generation;
		try {
			await cancelTurn(this.client, this.projectID, s.id, turn);
			// The harness has been asked; the next poll reads the turn cancelled. "Stopping" lasts until then (the
			// button follows the running turn), but not forever: a harness that ignores the cut lets Stop be pressed again.
			if (gen === this.generation && this.cancellingTurn === turn) {
				this.clearCancelTimer();
				this.cancelTimer = setTimeout(() => {
					if (this.cancellingTurn === turn) this.cancellingTurn = '';
				}, STOP_GRACE_MS);
			}
		} catch (e) {
			if (gen !== this.generation) return;
			this.cancellingTurn = '';
			this.cancelErrorTurn = turn;
			this.cancelError =
				e instanceof ApiError && e.status === 409
					? 'That turn had already ended.'
					: e instanceof ApiError && e.status === 501
						? "This session's agent cannot cancel a turn; stop the session instead."
						: describe(e, 'Could not cancel the turn. Please try again.');
		}
	};

	/**
	 * Answer a prompt of the open session, then read it again so the prompt shows as answered. Resolves true
	 * once the answer was sent, false when no session is open and nothing was sent (IMM-2582: Allow all counts
	 * only the sends). A refusal rejects.
	 */
	answerPrompt = async (requestID: string, a: PermissionAnswer): Promise<boolean> => {
		const s = this.session;
		if (!s) return false;
		const gen = this.generation;
		await answerPermission(this.client, this.projectID, s.id, requestID, a);
		if (gen === this.generation && !this.polling) this.poll(gen);
		return true;
	};

	/** Allow a prompt of the open session and store a project rule for it (IMM-2417), then read it again. */
	alwaysAllowPrompt = async (requestID: string, suggestionID: string) => {
		const s = this.session;
		if (!s) return;
		const gen = this.generation;
		await alwaysAllowPermission(this.client, this.projectID, s.id, requestID, suggestionID);
		if (gen === this.generation && !this.polling) this.poll(gen);
	};

	/**
	 * Set the open session's permission mode (IMM-2581), then read it again: turning Auto on allows the prompts it
	 * holds, so they show as answered. The mode shows at once; a refusal throws for the caller to say.
	 */
	setPermissionMode = async (mode: PermissionMode): Promise<PermissionModeChange | undefined> => {
		const s = this.session;
		if (!s) return;
		const gen = this.generation;
		const change = await setSessionPermissionMode(this.client, this.projectID, s.id, mode);
		if (gen === this.generation) {
			s.session.permission_mode = change.mode;
			if (!this.polling) this.poll(gen);
		}
		return change;
	};

	/** Called after a rename (IMM-2610), so the page can refresh the sessions list that shows the title too. */
	onRenamed: (() => void) | undefined;

	/**
	 * Rename the open session (IMM-2610). The new title shows at once in the thread and in the saved list; a
	 * refusal throws for the caller to say, and nothing changes. The sessions list reads it again through `onRenamed`.
	 */
	rename = async (title: string): Promise<void> => {
		const s = this.session;
		if (!s) return;
		const gen = this.generation;
		let c: Session;
		try {
			c = await renameSession(this.client, this.projectID, s.id, title);
		} catch (e) {
			throw new Error(describe(e, 'Could not rename the session. Please try again.'));
		}
		if (gen !== this.generation) return;
		s.session.title = c.title;
		this.saved = this.saved.map((x) => (x.id === s.id ? { ...x, title: c.title } : x));
		this.onRenamed?.();
	};

	/** Answer an agent's questions, then read the session again so they show as answered. */
	answerQuestion = async (requestID: string, replies: QuestionReply[]) => {
		const s = this.session;
		if (!s) return;
		const gen = this.generation;
		await answerQuestion(this.client, this.projectID, s.id, requestID, replies);
		if (gen === this.generation && !this.polling) this.poll(gen);
	};
}

/** A create refused (422) for its image_id: the problem names body.image_id (IMM-2484). */
export function refusesImage(e: unknown): boolean {
	if (!(e instanceof ApiError) || e.status !== 422) return false;
	const errs = Array.isArray(e.problem?.errors) ? e.problem.errors : [];
	return errs.some((x) => x?.location === 'body.image_id');
}
