<script lang="ts">
	import type { StorageClaim } from '$lib/api/storage';

	/**
	 * The claims of the storage view as a table (IMM-3153): one row per claim with its role, class, access modes,
	 * size, phase, the node its volume is pinned to and the pods that mount it. Read-only. `compact` drops the access
	 * mode column for the session's narrow panel.
	 */
	let { claims, caption, compact = false }: { claims: StorageClaim[]; caption: string; compact?: boolean } = $props();

	const ROLE: Record<string, string> = { files: 'Project files', sessions: 'Project sessions', repos: 'Session repositories', volume: 'Volume' };
	const roleLabel = (c: StorageClaim) => ROLE[c.role] ?? c.role;
	const pin = (c: StorageClaim) => (!c.node_pin_known ? 'Unknown' : !c.node_pin?.length ? 'Not node-local' : c.node_pin.join(', '));
	const modes = (c: StorageClaim) => (c.access_modes ?? []).join(', ') || '-';
</script>

<div class="wrap">
	<table class="table" class:compact>
		<caption class="sr-only">{caption}</caption>
		<thead>
			<tr>
				<th scope="col">Volume</th>
				<th scope="col">Class</th>
				{#if !compact}<th scope="col">Access</th>{/if}
				<th scope="col">Size</th>
				<th scope="col">State</th>
				<th scope="col">Node</th>
				<th scope="col">Mounted by</th>
			</tr>
		</thead>
		<tbody>
			{#each claims as c (c.name)}
				<tr data-role={c.role}>
					<th scope="row">
						{roleLabel(c)}
						<span class="meta">{c.name}</span>
					</th>
					<td>{c.storage_class || 'default'}</td>
					{#if !compact}<td>{modes(c)}</td>{/if}
					<td>{c.requested_size}</td>
					<td>
						<span class="phase" data-phase={c.phase}>{c.phase}</span>
						{#if c.differs_from_settings}<span class="meta">Differs from settings, migration pending</span>{/if}
					</td>
					<td>{pin(c)}</td>
					<td>
						{#if !c.mounted_by?.length}
							<span class="meta">Nothing</span>
						{:else}
							<ul class="pods" aria-label="Pods mounting {c.name}">
								{#each c.mounted_by as m (m.pod)}
									<li>
										{m.pod}
										<span class="meta">{m.phase}{m.node ? ` on ${m.node}` : ''}{m.session_id ? `, session ${m.session_id.slice(0, 8)}` : ''}</span>
									</li>
								{/each}
							</ul>
						{/if}
					</td>
				</tr>
			{/each}
		</tbody>
	</table>
</div>

<style>
	.wrap {
		overflow-x: auto;
		min-width: 0;
	}

	.table {
		border-collapse: collapse;
		width: 100%;
		font-size: 0.9rem;
	}

	th,
	td {
		text-align: left;
		vertical-align: top;
		padding: var(--space-xs, 0.25rem) var(--space-s, 0.5rem);
		border-bottom: var(--edge-width) solid var(--border);
		overflow-wrap: anywhere;
	}

	thead th {
		color: var(--ink-dim);
		font-weight: var(--font-semibold);
		white-space: nowrap;
	}

	tbody th {
		font-weight: var(--font-semibold);
	}

	.compact {
		font-size: 0.8rem;
	}

	.meta {
		display: block;
		color: var(--ink-dim);
		font-size: 0.8rem;
		font-weight: normal;
	}

	.phase[data-phase='Bound'] {
		color: var(--tone-green, inherit);
	}

	.phase[data-phase='Lost'] {
		color: var(--tone-red);
	}

	.pods {
		list-style: none;
		margin: 0;
		padding: 0;
	}
</style>
