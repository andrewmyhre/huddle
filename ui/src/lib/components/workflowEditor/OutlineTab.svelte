<script lang="ts">
	import { flatten, outlineOf, type OutlineItem } from './outline';
	import type { Flow } from './flow';
	import type { SectionDraft } from './sections';

	/**
	 * IMM-3257: the navigator's Outline tab: the sections and, under each, its groups, for-each and Repeat containers as a
	 * tree (arrow keys move, Right and Left open and close, Enter goes there). `scroller` is the graph's scrolling box; the
	 * item in view is marked as it scrolls, and a pressed item scrolls the graph to it and outlines it for a moment.
	 */
	let { flow, sections, scroller }: { flow: Flow; sections: SectionDraft[]; scroller: HTMLElement | undefined } = $props();

	const items = $derived(outlineOf(flow, sections));
	let closed = $state<Set<string>>(new Set());

	interface Line {
		item: OutlineItem;
		level: number;
		parent: string | null;
		index: number;
		size: number;
	}

	/** The lines shown: a closed item hides its children. */
	const lines = $derived.by(() => {
		const out: Line[] = [];
		const walk = (list: OutlineItem[], level: number, parent: string | null) =>
			list.forEach((item, index) => {
				out.push({ item, level, parent, index, size: list.length });
				if (!closed.has(item.id)) walk(item.children, level + 1, item.id);
			});
		walk(items, 1, null);
		return out;
	});

	/** Every item's parent, shown or not, for the scroll-spy to fall back on a closed ancestor. */
	const parents = $derived.by(() => {
		const m = new Map<string, string | null>();
		const walk = (list: OutlineItem[], parent: string | null) => {
			for (const it of list) {
				m.set(it.id, parent);
				walk(it.children, it.id);
			}
		};
		walk(items, null);
		return m;
	});
	const everything = $derived(flatten(items));

	let spied = $state<string | null>(null);
	/** The item the spy marks, or its nearest open ancestor. */
	const current = $derived.by(() => {
		let id: string | null = spied;
		const shown = new Set(lines.map((l) => l.item.id));
		while (id && !shown.has(id)) id = parents.get(id) ?? null;
		return id ?? lines[0]?.item.id ?? null;
	});

	let focused = $state<string | null>(null);
	const tabStop = $derived(lines.some((l) => l.item.id === focused) ? focused : current);

	const esc = (s: string) => CSS.escape(s);
	function targetOf(root: HTMLElement, item: OutlineItem): HTMLElement | null {
		if (item.sectionKey) return root.querySelector<HTMLElement>(`[data-section="${esc(item.sectionKey)}"]`);
		return item.rowId ? root.querySelector<HTMLElement>(`[data-row-id="${esc(item.rowId)}"]`) : null;
	}

	/** The last item whose top has passed the top of the graph's view (a little under it); binary search, as tops only grow. */
	function spy() {
		const root = scroller;
		if (!root || everything.length === 0) return;
		const box = root.getBoundingClientRect();
		const line = box.top + 48;
		let lo = 0;
		let hi = everything.length - 1;
		let found = 0;
		while (lo <= hi) {
			const mid = (lo + hi) >> 1;
			const el = targetOf(root, everything[mid]);
			if (el && el.getBoundingClientRect().top <= line) {
				found = mid;
				lo = mid + 1;
			} else hi = mid - 1;
		}
		// At the very end the last item may never reach the top: it is the one in view.
		if (root.scrollHeight > root.clientHeight && root.scrollTop + root.clientHeight >= root.scrollHeight - 2) found = everything.length - 1;
		spied = everything[found].id;
	}

	let frame = 0;
	function schedule() {
		if (frame) return;
		frame = requestAnimationFrame(() => {
			frame = 0;
			spy();
		});
	}

	$effect(() => {
		const root = scroller;
		if (!root) return;
		root.addEventListener('scroll', schedule, { passive: true });
		return () => {
			root.removeEventListener('scroll', schedule);
			if (frame) cancelAnimationFrame(frame);
			frame = 0;
		};
	});

	// An edit moves things: look again.
	$effect(() => {
		everything;
		scroller;
		schedule();
	});

	let flash: { el: HTMLElement; timer: ReturnType<typeof setTimeout> } | null = null;
	function go(item: OutlineItem) {
		const el = scroller ? targetOf(scroller, item) : null;
		if (!el) return;
		const still = typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
		el.scrollIntoView?.({ block: 'start', inline: 'nearest', behavior: still ? 'auto' : 'smooth' });
		if (flash) {
			clearTimeout(flash.timer);
			flash.el.removeAttribute('data-nav-flash');
		}
		el.setAttribute('data-nav-flash', '');
		flash = { el, timer: setTimeout(() => el.removeAttribute('data-nav-flash'), 1600) };
		spied = item.id;
	}

	// Leaving (narrow window, collapsed panel) must not strand the flash.
	$effect(() => () => {
		if (!flash) return;
		clearTimeout(flash.timer);
		flash.el.removeAttribute('data-nav-flash');
		flash = null;
	});

	function toggle(item: OutlineItem, open: boolean) {
		const next = new Set(closed);
		if (open) next.delete(item.id);
		else next.add(item.id);
		closed = next;
	}

	let tree: HTMLElement | undefined = $state();
	function focusLine(id: string) {
		focused = id;
		queueMicrotask(() => tree?.querySelector<HTMLElement>(`[data-outline-id="${esc(id)}"]`)?.focus());
	}

	function key(e: KeyboardEvent, at: number) {
		const line = lines[at];
		const has = line.item.children.length > 0;
		const open = has && !closed.has(line.item.id);
		const move = (to: number) => {
			e.preventDefault();
			if (lines[to]) focusLine(lines[to].item.id);
		};
		switch (e.key) {
			case 'ArrowDown':
				return move(at + 1);
			case 'ArrowUp':
				return move(at - 1);
			case 'Home':
				return move(0);
			case 'End':
				return move(lines.length - 1);
			case 'ArrowRight':
				e.preventDefault();
				if (has && !open) toggle(line.item, true);
				else if (open) focusLine(lines[at + 1].item.id);
				return;
			case 'ArrowLeft':
				e.preventDefault();
				if (open) toggle(line.item, false);
				else if (line.parent) focusLine(line.parent);
				return;
			case 'Enter':
			case ' ':
				e.preventDefault();
				go(line.item);
				return;
		}
	}
</script>

{#if lines.length === 0}
	<p class="empty">No groups yet.</p>
{:else}
	<div class="tree" role="tree" aria-label="Workflow outline" bind:this={tree} data-testid="outline">
		{#each lines as l, at (l.item.id)}
			{@const it = l.item}
			<div
				class="item {it.kind}"
				class:cur={current === it.id}
				role="treeitem"
				tabindex={tabStop === it.id ? 0 : -1}
				aria-level={l.level}
				aria-posinset={l.index + 1}
				aria-setsize={l.size}
				aria-expanded={it.children.length > 0 ? !closed.has(it.id) : undefined}
				aria-selected={current === it.id}
				aria-current={current === it.id ? 'location' : undefined}
				data-outline-id={it.id}
				style:padding-left="{0.25 + (l.level - 1) * 0.75}rem"
				style:--tone={it.color ? `var(--tone-${it.color})` : undefined}
				onclick={() => {
					focused = it.id;
					go(it);
				}}
				onfocus={() => (focused = it.id)}
				onkeydown={(e) => key(e, at)}
			>
				{#if it.children.length > 0}
					<button type="button" class="chev" tabindex="-1" aria-hidden="true" onclick={(e) => { e.stopPropagation(); toggle(it, closed.has(it.id)); }}>{closed.has(it.id) ? '▸' : '▾'}</button>
				{:else}
					<span class="chev"></span>
				{/if}
				{#if it.kind === 'foreach'}
					<svg class="glyph fe" viewBox="0 0 12 12" aria-hidden="true"><rect x="1.5" y="1.5" width="9" height="9" rx="2" fill="none" stroke="currentColor" stroke-dasharray="2 1.6" /></svg>
				{:else if it.kind === 'repeat'}
					<svg class="glyph rp" viewBox="0 0 12 12" aria-hidden="true"><path d="M2 6a4 4 0 0 1 7-2.6M10 6a4 4 0 0 1-7 2.6M9 1v2.6H6.4M3 11V8.4h2.6" fill="none" stroke="currentColor" stroke-width="1.2" /></svg>
				{/if}
				<span class="name">{it.label}</span>
				<span class="count" aria-label="{it.count} {it.count === 1 ? 'step' : 'steps'}">{it.count}</span>
			</div>
		{/each}
	</div>
{/if}

<style>
	.empty {
		margin: 0;
		padding: 0.375rem;
		color: var(--ink-dim);
		font-size: var(--text-s);
	}

	.tree {
		display: flex;
		flex-direction: column;
		padding: 0.1875rem;
	}

	.item {
		display: flex;
		align-items: center;
		gap: var(--space-xxs);
		min-height: 1.625rem;
		padding-right: 0.375rem;
		border-radius: var(--radius-xs);
		font-size: var(--text-s);
		cursor: pointer;
		user-select: none;
	}

	.item:hover {
		background: var(--hover);
	}

	.item:focus-visible {
		outline: 2px solid var(--focus-ring);
		outline-offset: -2px;
	}

	.item.cur {
		background: color-mix(in srgb, var(--accent) 9%, transparent);
		box-shadow: inset 2px 0 0 var(--accent);
		font-weight: var(--font-semibold);
	}

	.item.section .name {
		color: var(--tone, var(--ink));
		font-weight: var(--font-semibold);
	}

	.item:not(.section) .name {
		color: var(--ink-dim);
	}

	.item.cur .name {
		color: var(--ink);
	}

	.name {
		flex: 1;
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.count {
		color: var(--ink-dim);
		font-size: 0.6875rem;
		font-variant-numeric: tabular-nums;
	}

	.item.cur .count {
		color: var(--accent-text);
	}

	.chev {
		display: inline-flex;
		flex: none;
		align-items: center;
		justify-content: center;
		width: 0.75rem;
		padding: 0;
		border: 0;
		background: none;
		color: var(--ink-dim);
		font-size: 0.6875rem;
		cursor: pointer;
	}

	.glyph {
		flex: none;
		width: 0.75rem;
		height: 0.75rem;
	}

	.glyph.fe {
		color: var(--tone-teal);
	}

	.glyph.rp {
		color: var(--tone-pink);
	}
</style>
