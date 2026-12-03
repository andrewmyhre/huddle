import { untrack } from 'svelte';
import type { Organization, Project, Provider, CreateProjectInput, PatchProjectInput } from '$lib/api';

export type ProvidersStatus = 'loading' | 'ready' | 'failed' | 'forbidden';

/** What the model reads from the form's props, as getters so it follows them. */
export type ProjectFormInputs = {
	mode: () => 'add' | 'edit';
	existing: () => Project | undefined;
	providers: () => Provider[];
	providersStatus: () => ProvidersStatus;
	loadModels: () => ((providerID: string) => Promise<string[]>) | undefined;
	organizations: () => Organization[];
	busy: () => boolean;
	onOrganizationChange: () => ((organizationID: string) => void) | undefined;
	/** The organization an add form starts on (IMM-2558); read once, when the form is built. */
	preselected?: () => string | undefined;
};

/**
 * The state and rules of the project form (IMM-2459), kept apart from the
 * markup so the General and Providers tabs (and the add form, which shows
 * both) share one set of values and one payload. Moved out of
 * ProjectForm.svelte unchanged: what is sent, and when, is as documented there.
 */
export class ProjectFormModel {
	organization = $state('');
	name = $state('');
	slug = $state('');
	everyProvider = $state(true);
	picked = $state<{ provider_id: string; models: string[] }[]>([]);
	// Set by every change to the providers or models; see payload().
	providersTouched = $state(false);
	// The model id chosen or typed per provider, committed to a chip on Add.
	drafts = $state<Record<string, string>>({});
	// Per provider that allows every model: what loadModels answered. Each
	// provider is fetched once per form and stored under its own id, so
	// answers arriving out of order cannot land on the wrong provider.
	upstream = $state<Record<string, { status: 'loading' | 'ready' | 'failed'; models: string[] }>>({});

	private readonly seedName: string;

	constructor(private readonly inputs: ProjectFormInputs) {
		const existing = inputs.existing();
		const orgs = inputs.organizations();
		const preselected = inputs.preselected?.();
		this.organization = (preselected && orgs.some((o) => o.id === preselected) ? preselected : orgs[0]?.id) ?? '';
		this.seedName = existing?.name ?? '';
		this.name = this.seedName;
		this.slug = existing?.slug ?? '';
		this.everyProvider = existing ? existing.allowed_providers === null : true;
		// Copies, so editing the chips never aliases the project's own arrays.
		this.picked = (existing?.allowed_providers ?? []).map((pp) => ({
			provider_id: pp.provider_id,
			models: (pp.models ?? []).slice()
		}));
	}

	get mode() {
		return this.inputs.mode();
	}
	get existing() {
		return this.inputs.existing();
	}
	get providers() {
		return this.inputs.providers();
	}
	get providersStatus() {
		return this.inputs.providersStatus();
	}
	get organizations() {
		return this.inputs.organizations();
	}
	get busy() {
		return this.inputs.busy();
	}
	get editable() {
		return this.providersStatus === 'ready' || this.providersStatus === 'loading';
	}
	get lockedNote(): string | null {
		return this.providersStatus === 'forbidden'
			? 'You need access to the organization providers to change them here.'
			: this.providersStatus === 'failed'
				? 'Could not load providers, so they cannot be changed here.'
				: null;
	}

	/**
	 * Whether the form holds a change not yet saved, for the tab marker and the
	 * leave guard. In add mode, anything typed or chosen counts.
	 */
	get dirty(): boolean {
		if (this.mode === 'edit') return this.name.trim() !== this.seedName.trim() || this.providersTouched;
		return this.name.trim() !== '' || this.slug.trim() !== '' || !this.everyProvider;
	}

	pickedModels(id: string): string[] {
		return this.picked.find((p) => p.provider_id === id)?.models ?? [];
	}

	providerName(id: string): string {
		return this.providers.find((p) => p.id === id)?.name ?? id;
	}

	/** The models offered for a chosen provider, or null for free text. */
	offered(p: Provider): string[] | null {
		if (p.allowed_models.length > 0) return p.allowed_models;
		const u = this.upstream[p.id];
		return u?.status === 'ready' ? u.models : null;
	}

	/** Fetch the upstream models of each chosen provider that allows every model, once per provider. Call from an effect. */
	syncUpstream() {
		const loadModels = this.inputs.loadModels();
		if (!loadModels || this.everyProvider || !this.editable) return;
		const want = this.picked
			.map((x) => this.providers.find((p) => p.id === x.provider_id))
			.filter((p): p is Provider => !!p && p.allowed_models.length === 0);
		untrack(() => {
			for (const p of want) {
				if (this.upstream[p.id]) continue;
				void this.fetchModels(p.id, loadModels);
			}
		});
	}

	private async fetchModels(id: string, loadModels: (providerID: string) => Promise<string[]>) {
		this.upstream[id] = { status: 'loading', models: [] };
		try {
			const models = await loadModels(id);
			this.upstream[id] = { status: 'ready', models };
		} catch {
			this.upstream[id] = { status: 'failed', models: [] };
		}
	}

	/** Another organization has other providers: forget what was chosen from the last one. */
	changeOrganization(id: string) {
		this.organization = id;
		this.everyProvider = true;
		this.picked = [];
		this.inputs.onOrganizationChange()?.(id);
	}

	chooseEvery() {
		this.everyProvider = true;
		this.providersTouched = true;
	}

	/** Switch from every provider to choosing, starting with all selected. */
	startChoosing() {
		// Seeding from an unloaded list would silently mean "none".
		if (this.providersStatus !== 'ready') return;
		if (this.everyProvider) {
			this.everyProvider = false;
			this.providersTouched = true;
			if (this.picked.length === 0) this.picked = this.providers.map((p) => ({ provider_id: p.id, models: [] }));
		}
	}

	toggleProvider(id: string) {
		this.startChoosing();
		this.providersTouched = true;
		if (!this.picked.some((p) => p.provider_id === id)) {
			this.picked = [...this.picked, { provider_id: id, models: [] }];
		} else {
			this.picked = this.picked.filter((p) => p.provider_id !== id);
		}
	}

	/** Commit the chosen or typed model id (Add) to the provider's chips, deduped. */
	commitModel(providerID: string) {
		const m = (this.drafts[providerID] ?? '').trim();
		this.drafts[providerID] = '';
		if (m === '') return;
		if (this.pickedModels(providerID).includes(m)) return;
		this.providersTouched = true;
		this.picked = this.picked.map((p) => (p.provider_id === providerID ? { ...p, models: [...p.models, m] } : p));
	}

	removeModel(providerID: string, m: string) {
		this.providersTouched = true;
		this.picked = this.picked.map((p) => (p.provider_id === providerID ? { ...p, models: p.models.filter((x) => x !== m) } : p));
	}

	/** The payload to hand to onSubmit. */
	payload(): CreateProjectInput | PatchProjectInput {
		const allowed = this.everyProvider
			? null
			: this.picked.map((p) => ({
					provider_id: p.provider_id,
					...(p.models.length > 0 ? { models: p.models.slice() } : {})
				}));
		// On edit, send only a change. On create, omitting the key already
		// means every provider, so send it only for a narrower choice.
		const send = this.providersStatus === 'ready' && (this.mode === 'edit' ? this.providersTouched : !this.everyProvider);
		const providersPart = send ? { allowed_providers: allowed } : {};
		if (this.mode === 'edit') return { name: this.name.trim(), ...providersPart };
		// The form may mount before the organizations arrive: fall back to the first.
		const org = this.organization || this.organizations[0]?.id || '';
		return { name: this.name.trim(), slug: this.slug.trim(), ...(org ? { organization: org } : {}), ...providersPart };
	}
}
