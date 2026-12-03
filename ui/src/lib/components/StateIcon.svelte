<script module lang="ts">
	import type { RowState } from '$lib/activity';

	/**
	 * Each state's icon shapes (static markup on a 24 grid), so a new state is
	 * one more line here, one in STATE_LABELS and ROLLUP_ORDER
	 * (activity.ts), and its `--tone` rule where the others are.
	 *
	 * Running (IMM-2897) is Huddle's branded H progress mark, the same animation
	 * as the spinner in the stream (HuddleSpinner, IMM-2854): three lines
	 * converge to form the H, it turns half over, then they draw apart. Its keyframes
	 * and geometry (transform-box, transform-origin) live in this component's
	 * style block.
	 */
	export const STATE_ICONS: Record<RowState, string> = {
		running:
			'<g class="huddle-turn"><line class="huddle-left" x1="6.9" y1="4.6" x2="6.9" y2="19.4"/><line class="huddle-right" x1="17.1" y1="4.6" x2="17.1" y2="19.4"/><line class="huddle-bar" x1="6.9" y1="12" x2="17.1" y2="12"/></g>',
		starting: '<circle cx="12" cy="12" r="9" stroke-dasharray="2 3.4"/><circle cx="12" cy="12" r="2.5" fill="currentColor" stroke="none" opacity=".5"/>',
		queued: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
		waiting: '<circle cx="12" cy="12" r="9"/><circle class="pulse" cx="8" cy="12" r="1.3" fill="currentColor" stroke="none"/><circle class="pulse d2" cx="12" cy="12" r="1.3" fill="currentColor" stroke="none"/><circle class="pulse d3" cx="16" cy="12" r="1.3" fill="currentColor" stroke="none"/>',
		stopping: '<circle class="spin" cx="12" cy="12" r="9" stroke-dasharray="4 3.6"/><rect x="9" y="9" width="6" height="6" rx=".5" fill="currentColor" stroke="none"/>',
		idle: '<circle cx="12" cy="12" r="9"/><path d="M10 9v6M14 9v6"/>',
		lost: '<path d="M12 2.5 21.5 12 12 21.5 2.5 12z"/><path d="M12 8v4.5M12 16h.01"/>',
		stopped: '<circle cx="12" cy="12" r="9"/><rect x="9" y="9" width="6" height="6" rx=".5" fill="currentColor" stroke="none"/>',
		failed: '<circle cx="12" cy="12" r="9.5" fill="currentColor" stroke="none"/><path d="M8.5 8.5l7 7M15.5 8.5l-7 7" stroke="var(--surface)" stroke-width="2.4"/>',
		interrupted: '<circle cx="12" cy="12" r="9"/><path d="M6 18 18 6"/>',
		done: '<circle cx="12" cy="12" r="9"/><path d="M8 12.5l2.7 2.7L16 9.5"/>'
	};
</script>

<script lang="ts">
	/**
	 * The status icon of a phone card or sub-agent row (IMM-2233, the agreed
	 * phone-cards mockup): a shape per state, so colour is never the
	 * only cue. Running turns and Waiting for input pulses, both stilled by
	 * prefers-reduced-motion. Takes its colour from `--tone` (data-state on an
	 * ancestor).
	 */
	let { state, size = 16, stroke = 2 }: { state: RowState; size?: number; stroke?: number } = $props();
</script>

<svg
	width={size}
	height={size}
	viewBox="0 0 24 24"
	fill="none"
	stroke="currentColor"
	stroke-width={stroke}
	stroke-linecap="round"
	stroke-linejoin="round"
	aria-hidden="true"
	data-icon={state}
>
	{@html STATE_ICONS[state]}
</svg>

<style>
	svg {
		flex: none;
		color: var(--tone);
	}

	svg :global(.spin) {
		transform-origin: 12px 12px;
		animation: spin 1.1s linear infinite;
	}

	svg :global(.pulse) {
		animation: pulse 1.4s ease-in-out infinite;
	}

	svg :global(.pulse.d2) {
		animation-delay: 0.2s;
	}

	svg :global(.pulse.d3) {
		animation-delay: 0.4s;
	}

	/* The running H (IMM-2897), the same mark as the spinner in the stream
	   (HuddleSpinner, IMM-2854). The lines' geometry lives on the 24 grid here,
	   so transform-origin and the 180-degree turn centre on 12 12. */
	svg :global(.huddle-turn) {
		transform-box: view-box;
		transform-origin: 12px 12px;
		animation: huddle-turn 2s ease-in-out infinite;
	}
	svg :global(.huddle-left),
	svg :global(.huddle-right),
	svg :global(.huddle-bar) {
		transform-box: view-box;
		transform-origin: 12px 12px;
		animation-duration: 2s;
		animation-iteration-count: infinite;
		animation-timing-function: ease-in-out;
	}
	svg :global(.huddle-left) {
		animation-name: huddle-left;
	}
	svg :global(.huddle-right) {
		animation-name: huddle-right;
	}
	svg :global(.huddle-bar) {
		animation-name: huddle-bar;
	}

	@keyframes spin {
		to {
			transform: rotate(360deg);
		}
	}

	/* 0-30%: converge. 30-70%: the formed H turns half over. 70-100%: draw apart. */
	@keyframes huddle-turn {
		0%,
		30% {
			transform: rotate(0deg);
		}
		70%,
		100% {
			transform: rotate(180deg);
		}
	}
	@keyframes huddle-left {
		0%,
		100% {
			transform: translate(-4.5px, -4.5px);
			opacity: 0.35;
		}
		30%,
		70% {
			transform: none;
			opacity: 1;
		}
	}
	@keyframes huddle-right {
		0%,
		100% {
			transform: translate(4.5px, 4.5px);
			opacity: 0.35;
		}
		30%,
		70% {
			transform: none;
			opacity: 1;
		}
	}
	@keyframes huddle-bar {
		0%,
		100% {
			transform: scaleX(0.2);
			opacity: 0.35;
		}
		30%,
		70% {
			transform: none;
			opacity: 1;
		}
	}

	@keyframes pulse {
		50% {
			opacity: 0.25;
		}
	}

	@media (prefers-reduced-motion: reduce) {
		/* Every animation off: the H rests formed, which is the lines' own
		   static geometry (no transform, full opacity). */
		svg :global(.spin),
		svg :global(.pulse),
		svg :global(.huddle-turn),
		svg :global(.huddle-left),
		svg :global(.huddle-right),
		svg :global(.huddle-bar) {
			animation: none;
		}
	}
</style>
