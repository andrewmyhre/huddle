<script lang="ts">
	import { tick } from 'svelte';
	import { overviewOf, scrollFor, viewportRect, type Viewport } from './overview';
	import type { Flow } from './flow';
	import type { RunGraph } from './runGraph';
	import type { SectionDraft } from './sections';

	/**
	 * IMM-3260: the navigator's Overview tab: a minimap of the whole graph, with the part of it in view outlined. Pressing or
	 * dragging on it scrolls the graph there; it follows the graph's scroll and size. `scroller` is the graph's scrolling box.
	 * In run mode (`run`) each step's block shows its state.
	 */
	let { flow, sections, scroller, run }: { flow: Flow; sections: SectionDraft[]; scroller: HTMLElement | undefined; run?: RunGraph | null } = $props();

	const MAX_HEIGHT = 288;

	const ov = $derived(overviewOf(flow, sections));

	let box: HTMLElement | undefined = $state();
	let avail = $state(0);
	const scale = $derived(avail > 0 ? Math.min(avail / ov.width, MAX_HEIGHT / ov.height) : 0);
	const pxW = $derived(ov.width * scale);
	const pxH = $derived(ov.height * scale);

	let view = $state<Viewport>({ scrollTop: 0, scrollLeft: 0, clientWidth: 0, clientHeight: 0, scrollWidth: 0, scrollHeight: 0 });
	const vp = $derived(viewportRect(view, ov));

	function read() {
		const r = scroller;
		if (!r) return;
		view = { scrollTop: r.scrollTop, scrollLeft: r.scrollLeft, clientWidth: r.clientWidth, clientHeight: r.clientHeight, scrollWidth: r.scrollWidth, scrollHeight: r.scrollHeight };
	}

	// The graph's scroll and size (and so the content's) move the viewport rectangle.
	$effect(() => {
		const root = scroller;
		if (!root) {
			view = { scrollTop: 0, scrollLeft: 0, clientWidth: 0, clientHeight: 0, scrollWidth: 0, scrollHeight: 0 };
			return;
		}
		read();
		root.addEventListener('scroll', read, { passive: true });
		const ro = typeof ResizeObserver === 'function' ? new ResizeObserver(read) : null;
		ro?.observe(root);
		for (const child of Array.from(root.children)) ro?.observe(child);
		// The graph replaces the loading text later: watch whatever child arrives.
		const mo =
			typeof MutationObserver === 'function'
				? new MutationObserver((records) => {
						for (const r of records) for (const n of Array.from(r.addedNodes)) if (n instanceof Element) ro?.observe(n);
						read();
					})
				: null;
		mo?.observe(root, { childList: true });
		window.addEventListener('resize', read);
		return () => {
			root.removeEventListener('scroll', read);
			window.removeEventListener('resize', read);
			ro?.disconnect();
			mo?.disconnect();
		};
	});

	// An edit changes the content's height: look again.
	$effect(() => {
		ov;
		tick().then(read);
	});

	// The minimap's own width.
	$effect(() => {
		const el = box;
		if (!el) return;
		const measure = () => (avail = el.clientWidth);
		measure();
		const ro = typeof ResizeObserver === 'function' ? new ResizeObserver(measure) : null;
		ro?.observe(el);
		return () => ro?.disconnect();
	});

	let dragging = false;
	function scrollTo(e: PointerEvent) {
		const root = scroller;
		const el = e.currentTarget as HTMLElement;
		if (!root || pxW <= 0 || pxH <= 0) return;
		const r = el.getBoundingClientRect();
		const fx = Math.min(1, Math.max(0, (e.clientX - r.left) / pxW));
		const fy = Math.min(1, Math.max(0, (e.clientY - r.top) / pxH));
		const to = scrollFor(fx, fy, { scrollTop: root.scrollTop, scrollLeft: root.scrollLeft, clientWidth: root.clientWidth, clientHeight: root.clientHeight, scrollWidth: root.scrollWidth, scrollHeight: root.scrollHeight });
		root.scrollTo ? root.scrollTo({ left: to.left, top: to.top, behavior: 'auto' }) : ((root.scrollLeft = to.left), (root.scrollTop = to.top));
		read();
	}
	function down(e: PointerEvent) {
		if (e.button > 0) return;
		dragging = true;
		(e.currentTarget as HTMLElement).setPointerCapture?.(e.pointerId);
		scrollTo(e);
	}
	function move(e: PointerEvent) {
		if (dragging) scrollTo(e);
	}
	function up() {
		dragging = false;
	}

	const stateOf = (id: string | undefined) => (id && run ? run.cards[id]?.state : undefined);
</script>

<div class="wrap" bind:this={box}>
	{#if flow.rows.length === 0}
		<p class="empty">No steps yet.</p>
	{:else}
		<div
			class="mm"
			role="slider"
			tabindex="0"
			aria-label="Workflow overview: press or drag to scroll the graph"
			aria-orientation="vertical"
			aria-valuemin="0"
			aria-valuemax="100"
			aria-valuenow={Math.round(ov.height > vp.h ? (vp.y / (ov.height - vp.h)) * 100 : 0)}
			data-testid="overview"
			style:width="{pxW}px"
			style:height="{pxH}px"
			onpointerdown={down}
			onpointermove={move}
			onpointerup={up}
			onpointercancel={up}
			onlostpointercapture={up}
			onkeydown={(e) => {
				const root = scroller;
				if (!root) return;
				const dy = e.key === 'ArrowDown' ? 1 : e.key === 'ArrowUp' ? -1 : 0;
				if (!dy) return;
				e.preventDefault();
				root.scrollTop += dy * root.clientHeight * 0.5;
				read();
			}}
		>
			<svg width={pxW} height={pxH} viewBox="0 0 {ov.width} {ov.height}" preserveAspectRatio="none" aria-hidden="true">
				{#each ov.bands as b (b.key)}
					<rect class="band" x="0" y={b.y} width={ov.width} height={b.h} style:--tone="var(--tone-{b.color})" data-band={b.key} />
				{/each}
				{#each ov.blocks as b, i (i)}
					<rect class="b {b.kind}" data-run-state={stateOf(b.stepId)} x={b.x} y={b.y} width={b.w} height={b.h} rx="1.5" />
				{/each}
			</svg>
			<div class="vp" data-testid="overview-viewport" style:left="{vp.x * scale}px" style:top="{vp.y * scale}px" style:width="{vp.w * scale}px" style:height="{vp.h * scale}px"></div>
		</div>
	{/if}
</div>

<style>
	.wrap {
		padding: 0.375rem;
	}

	.empty {
		margin: 0;
		color: var(--ink-dim);
		font-size: var(--text-s);
	}

	.mm {
		position: relative;
		margin: 0 auto;
		cursor: pointer;
		touch-action: none;
		user-select: none;
	}

	.mm:focus-visible {
		outline: 2px solid var(--focus-ring);
		outline-offset: 2px;
	}

	svg {
		position: absolute;
		top: 0;
		left: 0;
		display: block;
	}

	.band {
		fill: color-mix(in srgb, var(--tone, var(--tone-gray)) 12%, transparent);
	}

	.b {
		stroke-width: 1;
		vector-effect: non-scaling-stroke;
	}

	.b.step {
		fill: color-mix(in srgb, var(--wf-step, var(--tone-blue)) 55%, var(--page));
	}

	.b.gate {
		fill: color-mix(in srgb, var(--wf-gate, var(--tone-orange)) 60%, var(--page));
	}

	.b.group,
	.b.foreach,
	.b.repeat {
		--box: var(--wf-group, var(--tone-purple));
		fill: color-mix(in srgb, var(--box) 7%, var(--page));
		stroke: color-mix(in srgb, var(--box) 55%, transparent);
	}

	.b.foreach {
		--box: var(--wf-foreach, var(--tone-teal));
		stroke-dasharray: 3 2;
	}

	.b.repeat {
		--box: var(--wf-repeat, var(--tone-pink));
	}

	.b[data-run-state='running'] {
		fill: var(--tone-blue);
	}

	.b[data-run-state='waiting'] {
		fill: var(--tone-amber);
	}

	.b[data-run-state='finished'] {
		fill: var(--tone-green);
	}

	.b[data-run-state='failed'] {
		fill: var(--red);
	}

	.b[data-run-state='pending'],
	.b[data-run-state='skipped'],
	.b[data-run-state='cancelled'] {
		opacity: 0.45;
	}

	.vp {
		position: absolute;
		box-sizing: border-box;
		border: 1.5px solid var(--accent);
		border-radius: 2px;
		background: color-mix(in srgb, var(--accent) 9%, transparent);
		pointer-events: none;
	}
</style>
