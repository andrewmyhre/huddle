<script lang="ts">
	import type { Project, Provider, CreateProjectInput, PatchProjectInput } from '$lib/api';
	import ProjectForm from './ProjectForm.svelte';
	import ProjectDefault from './ProjectDefault.svelte';
	import ProjectImages from './ProjectImages.svelte';
	import ProjectInstructions from './ProjectInstructions.svelte';
	import PersonalMcpSwitch from './PersonalMcpSwitch.svelte';
	import ProjectPermissionRules from './ProjectPermissionRules.svelte';
	import DefaultPermissionMode from './DefaultPermissionMode.svelte';
	import ProjectNetwork from './ProjectNetwork.svelte';
	import ProjectKubernetes from './ProjectKubernetes.svelte';
	import ProjectMcpServers from './ProjectMcpServers.svelte';
	import ProjectSkills from './ProjectSkills.svelte';
	import ProjectProfiles from './ProjectProfiles.svelte';
	import ProjectIntegrations from './ProjectIntegrations.svelte';
	import type { McpCallback } from '$lib/mcpCallback';
	import ProjectSecrets from './ProjectSecrets.svelte';
	import ProjectTokens from './ProjectTokens.svelte';
	import TokenRotateAction from './TokenRotateAction.svelte';
	import TabList from './TabList.svelte';
	import { PROJECT_SETTINGS_TABS, parseTab, panelId, tabId, type SettingsTab } from './settingsTabs';

	/**
	 * A project's edit page as tabs (IMM-2459). The page owns which tab is
	 * showing (it keeps it in the URL); this renders the bar and the panels.
	 *
	 * One Save for the form tabs (General, Providers): they are one PATCH of
	 * name and allowed_providers, and splitting it would change what is sent.
	 * The other tabs already act on their own (save a default, mint or revoke
	 * a token, delete a rule), so each keeps its own buttons. Every panel stays
	 * mounted and is only hidden, so a typed value or a token secret just
	 * revealed survives a tab switch; a tab with an unsaved form change is
	 * marked, and the page asks before the change is discarded.
	 *
	 * To add a tab (Network, Secrets): an entry in PROJECT_SETTINGS_TABS with
	 * kind 'own', and a panel block below. The other tabs are not touched.
	 */
	let {
		project,
		tab,
		onTabChange,
		providers = [],
		providersStatus = 'ready',
		loadModels,
		onSubmit,
		busy = false,
		onDirtyChange,
		onDefaultSaved,
		canEdit = true,
		canEditEgress = false,
		isGlobalAdmin = false,
		canEditImages = false,
		canManageMcp = false,
		canManageSkills = false,
		canManageProfiles = false,
		canManageIntegrations = false,
		orgEmailHref = null,
		mcpCallback = null,
		onMcpCallbackHandled
	}: {
		project: Project;
		tab: string | null;
		onTabChange: (key: string) => void;
		providers?: Provider[];
		providersStatus?: 'loading' | 'ready' | 'failed' | 'forbidden';
		loadModels?: (providerID: string) => Promise<string[]>;
		onSubmit: (payload: CreateProjectInput | PatchProjectInput) => void;
		busy?: boolean;
		onDirtyChange?: (dirty: boolean) => void;
		onDefaultSaved?: () => void;
		// Whether the caller may use the self-saving sections (Projects: Patch).
		canEdit?: boolean;
		// Whether the caller may change the egress allow-list (ProjectEgress: Create, Delete).
		canEditEgress?: boolean;
		// Whether the caller is the global Admin, who sees the Protected namespaces section (IMM-2915).
		isGlobalAdmin?: boolean;
		// Whether the caller may allow, remove and set the default image (ProjectImages: Create, Patch, Delete).
		canEditImages?: boolean;
		// Whether the caller may register, connect and remove MCP servers (ProjectMCPServers: Create, Patch, Delete).
		canManageMcp?: boolean;
		// Whether the caller may upload, replace and delete skills and switch inherited ones off (ProjectSkills: Create, Patch, Delete).
		canManageSkills?: boolean;
		// Whether the caller may add, edit and delete profiles and switch inherited ones off (ProjectProfiles: Create, Patch, Delete).
		canManageProfiles?: boolean;
		// Whether the caller may link and unlink integration resources (ProjectIntegrations: Create, Delete).
		canManageIntegrations?: boolean;
		// The organization's Email tab, when the caller may manage the organization (the MCP tab's Huddle Mail row links to it).
		orgEmailHref?: string | null;
		// What the MCP OAuth callback sent the browser back with, if anything.
		mcpCallback?: McpCallback | null;
		onMcpCallbackHandled?: () => void;
	} = $props();

	const idBase = 'ps';
	let dirty = $state(false);
	const active = $derived(parseTab(tab));
	// Without Projects: Patch only the member tabs show (Images, read-only below a
	// Project Manager): the form tabs' Save would be refused, so they are not offered.
	const visible = $derived(PROJECT_SETTINGS_TABS.filter((t) => canEdit || t.kind === 'member'));
	const shown = $derived(visible.some((t) => t.key === active) ? active : (visible[0]?.key ?? 'general'));
	const bar = $derived<SettingsTab[]>(
		visible.map((t) => ({ key: t.key, label: t.label, marked: dirty && t.kind === 'form' }))
	);

	function dirtyChanged(d: boolean) {
		dirty = d;
		onDirtyChange?.(d);
	}
</script>

<TabList tabs={bar} active={shown} onselect={onTabChange} {idBase} label="Project settings" />

<div class="panels">
	{#if canEdit}
		<ProjectForm
			mode="edit"
			existing={project}
			{providers}
			{providersStatus}
			{loadModels}
			{busy}
			{onSubmit}
			tab={shown}
			{idBase}
			onDirtyChange={dirtyChanged}
		/>
	{/if}

	<div role="tabpanel" id={panelId(idBase, 'images')} aria-labelledby={tabId(idBase, 'images')} hidden={shown !== 'images'}>
		{#key project.id}
			<ProjectImages projectID={project.id} canEdit={canEditImages} />
		{/key}
	</div>

	<div role="tabpanel" id={panelId(idBase, 'kubernetes')} aria-labelledby={tabId(idBase, 'kubernetes')} hidden={shown !== 'kubernetes'}>
		{#key project.id}
			<ProjectKubernetes projectID={project.id} />
		{/key}
	</div>

	<div role="tabpanel" id={panelId(idBase, 'mcp')} aria-labelledby={tabId(idBase, 'mcp')} hidden={shown !== 'mcp'}>
		{#key project.id}
			<ProjectMcpServers
				projectID={project.id}
				canManage={canManageMcp}
				canLinkSecrets={canEdit}
				{orgEmailHref}
				callback={mcpCallback}
				onCallbackHandled={onMcpCallbackHandled}
			/>
			{#if canEdit}
				<PersonalMcpSwitch scope="project" id={project.id} />
			{/if}
		{/key}
	</div>

	<div role="tabpanel" id={panelId(idBase, 'skills')} aria-labelledby={tabId(idBase, 'skills')} hidden={shown !== 'skills'}>
		{#key project.id}
			<ProjectSkills projectID={project.id} canManage={canManageSkills} />
		{/key}
	</div>

	<div role="tabpanel" id={panelId(idBase, 'profiles')} aria-labelledby={tabId(idBase, 'profiles')} hidden={shown !== 'profiles'}>
		{#key project.id}
			<ProjectProfiles projectID={project.id} canManage={canManageProfiles} />
		{/key}
	</div>

	<div role="tabpanel" id={panelId(idBase, 'integrations')} aria-labelledby={tabId(idBase, 'integrations')} hidden={shown !== 'integrations'}>
		{#key project.id}
			<ProjectIntegrations projectID={project.id} canManage={canManageIntegrations} />
		{/key}
	</div>

	{#if canEdit}
		<div role="tabpanel" id={panelId(idBase, 'default')} aria-labelledby={tabId(idBase, 'default')} hidden={shown !== 'default'}>
			{#key project.id}
				<ProjectDefault projectID={project.id} current={project.default} onSaved={() => onDefaultSaved?.()} />
			{/key}
		</div>
		<div role="tabpanel" id={panelId(idBase, 'instructions')} aria-labelledby={tabId(idBase, 'instructions')} hidden={shown !== 'instructions'}>
			{#key project.id}
				<ProjectInstructions projectID={project.id} />
			{/key}
		</div>
		<div role="tabpanel" id={panelId(idBase, 'tokens')} aria-labelledby={tabId(idBase, 'tokens')} hidden={shown !== 'tokens'}>
			<ProjectTokens projectID={project.id} slug={project.slug} active={shown === 'tokens'}>
				{#snippet rowActions(t, actions)}
					<TokenRotateAction token={t} rotate={actions.rotate} busy={actions.busy} />
				{/snippet}
			</ProjectTokens>
		</div>
		<div role="tabpanel" id={panelId(idBase, 'permissions')} aria-labelledby={tabId(idBase, 'permissions')} hidden={shown !== 'permissions'}>
			{#key project.id}
				<DefaultPermissionMode scope={{ tier: 'project', id: project.id }} />
				<ProjectPermissionRules projectID={project.id} />
			{/key}
		</div>
		<div role="tabpanel" id={panelId(idBase, 'secrets')} aria-labelledby={tabId(idBase, 'secrets')} hidden={shown !== 'secrets'}>
			{#key project.id}
				<ProjectSecrets projectID={project.id} />
			{/key}
		</div>
		<div role="tabpanel" id={panelId(idBase, 'network')} aria-labelledby={tabId(idBase, 'network')} hidden={shown !== 'network'}>
			{#key project.id}
				<ProjectNetwork projectID={project.id} canEdit={canEditEgress} {isGlobalAdmin} />
			{/key}
		</div>
	{/if}
</div>

<style>
	.panels {
		display: grid;
		gap: var(--space-m);
		min-width: 0;
		margin-top: var(--space-m);
	}

	[role='tabpanel'][hidden] {
		display: none;
	}
</style>
