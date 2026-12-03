<script lang="ts">
	/**
	 * What a person who invites someone into a project of a personal organization needs to know (IMM-2739,
	 * docs/personal-organization.md, Question 4). Shown above the invite and bind forms of the organization tabs when the
	 * organization is personal. Generic on purpose: the invite call cannot know the address's other bindings.
	 */
</script>

<div class="personal-note" role="note" aria-label="About adding people to a personal project" data-testid="personal-members-note">
	<p>A personal organization stays its owner's alone: people join one of its projects, never the organization, and they see only the projects they are added to.</p>
	<ul>
		<li>A member can start sessions that spend the providers added to this organization.</li>
		<li>
			When the installation is invite-only, a project here does not let anyone sign in. Someone with no other invitation or binding is refused at sign-in, so invite them to an organization first.
		</li>
	</ul>
</div>

<style>
	.personal-note {
		margin: 0 0 var(--space-m, 1rem);
		padding: var(--space-s, 0.5rem) var(--space-m, 1rem);
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-left: 3px solid var(--tone-amber);
		border-radius: var(--radius-s, 6px);
		font-size: var(--text-s, 0.85rem);
		overflow-wrap: anywhere;
	}

	p,
	ul {
		margin: var(--space-xs, 0.4rem) 0;
	}

	ul {
		padding-left: 1.2rem;
	}
</style>
