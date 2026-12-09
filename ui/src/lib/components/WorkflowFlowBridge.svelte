<script lang="ts" module>
	/** The few Svelte Flow instance calls the canvas needs; the hook only works inside the flow, so this child hands them out. */
	export interface FlowApi {
		zoomIn(): void;
		zoomOut(): void;
		fit(): void;
		toFlow(clientX: number, clientY: number): { x: number; y: number };
	}
</script>

<script lang="ts">
	import { useSvelteFlow } from '@xyflow/svelte';

	let { api = $bindable() }: { api?: FlowApi } = $props();
	const flow = useSvelteFlow();
	api = {
		zoomIn: () => void flow.zoomIn(),
		zoomOut: () => void flow.zoomOut(),
		fit: () => void flow.fitView({ padding: '24px', maxZoom: 1, duration: 0 }),
		toFlow: (x, y) => flow.screenToFlowPosition({ x, y })
	};
</script>
