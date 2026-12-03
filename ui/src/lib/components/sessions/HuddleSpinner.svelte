<script lang="ts">
	/**
	 * Huddle's "H" as a progress mark (IMM-2854): three lines converge to form the H, the formed H turns half
	 * over, then the lines draw apart again. An H looks the same turned 180 degrees, so the loop has no seam.
	 * CSS only. `still` (and prefers-reduced-motion) shows the formed H at rest.
	 */
	let { still = false }: { still?: boolean } = $props();
</script>

<svg class="huddle" class:still width="16" height="16" viewBox="0 0 16 16" aria-hidden="true" focusable="false">
	<g class="turn">
		<line class="left" x1="4" y1="2.5" x2="4" y2="13.5" />
		<line class="right" x1="12" y1="2.5" x2="12" y2="13.5" />
		<line class="bar" x1="4" y1="8" x2="12" y2="8" />
	</g>
</svg>

<style>
	.huddle {
		flex: none;
		display: block;
		overflow: visible;
		fill: none;
		stroke: currentColor;
		stroke-width: 2;
		stroke-linecap: round;
	}

	.huddle line,
	.huddle .turn {
		transform-box: view-box;
		transform-origin: 8px 8px;
		animation-duration: 2s;
		animation-iteration-count: infinite;
		animation-timing-function: ease-in-out;
	}

	.turn {
		animation-name: huddle-turn;
	}
	.left {
		animation-name: huddle-left;
	}
	.right {
		animation-name: huddle-right;
	}
	.bar {
		animation-name: huddle-bar;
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
			transform: translate(-3px, -3px);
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
			transform: translate(3px, 3px);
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

	.still line,
	.still .turn {
		animation: none;
	}

	@media (prefers-reduced-motion: reduce) {
		.huddle line,
		.huddle .turn {
			animation: none;
		}
	}
</style>
