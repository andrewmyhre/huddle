<script lang="ts">
	import { BaseEdge, EdgeLabel, EdgeReconnectAnchor, type EdgeProps, type Edge } from '@xyflow/svelte';
	import { HANDLE_OFFSET, anchorSizes, handleReach, pathD, pathMid, route, type Point } from '$lib/workflowCanvas';
	import { getCanvasContext, type LinkEdgeData } from './workflowCanvasContext';

	/**
	 * A link between an output and an input (IMM-3168). Svelte Flow places the two ends from the measured handles;
	 * the route between them is `route()` from `workflowCanvas.ts`: out of the output eastward, into the input from
	 * the west, bending at right angles, around the cards in the way. A manager gets an end handle at each end
	 * (IMM-3045) while the link is selected, hovered or being dragged, and Remove link on the selected one.
	 */
	let { id, sourceX, sourceY, targetX, targetY, data }: EdgeProps<Edge<LinkEdgeData>> = $props();
	const ctx = getCanvasContext();
	const d = $derived(data as LinkEdgeData);
	const a = $derived<Point>({ x: sourceX, y: sourceY });
	const b = $derived<Point>({ x: targetX, y: targetY });
	const pts = $derived(route(a, b, d.obstacles));
	const mid = $derived(pathMid(pts));
	const shown = $derived(ctx.canManage && !d.grouped && ctx.handleLink === id);
	const off = $derived(Math.max(HANDLE_OFFSET, HANDLE_OFFSET / ctx.zoom));
	const sx = $derived(a.x + off);
	const tx = $derived(b.x - off);
	const sizes = $derived(anchorSizes(Math.hypot(tx - sx, b.y - a.y), ctx.zoom));
</script>

<BaseEdge {id} path={pathD(pts)} interactionWidth={28} class="wf-line {ctx.selectedLink === id ? 'on' : ''} {d.run ? `run-${d.run}` : ''}" data-link={id} />
{#if shown}
	{#if !d.start && sizes.source > 0}
		<EdgeReconnectAnchor type="source" position={{ x: sx, y: a.y }} size={sizes.source} class="wf-anchor" onpointerenter={() => ctx.hoverLink(id)} onpointerleave={() => ctx.hoverLink(null)} data-relink="source" data-link-id={id} aria-label="Reroute the source end of the link from {d.label}">
			<span class="wf-anchor-dot"></span>
		</EdgeReconnectAnchor>
	{/if}
	<EdgeReconnectAnchor type="target" position={{ x: tx, y: b.y }} size={handleReach(ctx.zoom)} class="wf-anchor" onpointerenter={() => ctx.hoverLink(id)} onpointerleave={() => ctx.hoverLink(null)} data-relink="target" data-link-id={id} aria-label="Reroute the target end of the link from {d.label}">
		<span class="wf-anchor-dot"></span>
	</EdgeReconnectAnchor>
{/if}
{#if ctx.selectedLink === id && ctx.canManage && !d.grouped}
	<EdgeLabel x={mid.x} y={mid.y} class="wf-remove">
		<button type="button" class="nodrag nopan link-remove" style="transform: scale({1 / ctx.zoom})" onclick={() => ctx.removeLink(id)}>Remove link</button>
	</EdgeLabel>
{/if}
