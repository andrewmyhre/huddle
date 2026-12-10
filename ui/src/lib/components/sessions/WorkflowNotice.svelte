<script lang="ts">
	import type { WorkflowNoticeView } from '$lib/workflowNotice';
	import { branchName } from '$lib/workflowBranch';

	/** A workflow progress element of the session stream (IMM-3093): a step header, a branch line, or a run card. */
	let { notice }: { notice: WorkflowNoticeView } = $props();
	const d = $derived(notice.data);
</script>

{#if notice.code === 'workflow_step_started'}
	<h3 class="wfstep" data-testid="workflow-step" data-workflow-notice={notice.code}>
		{#if d.step_number && d.step_count}Step {d.step_number} of {d.step_count}: {d.step}{#if d.branch}{' '}<span class="wflabel" data-testid="workflow-branch-name">({branchName(d.branch)})</span>{/if}{:else}{notice.text}{/if}
	</h3>
{:else if notice.code === 'workflow_step_answered'}
	<p class="wfbranch" data-testid="workflow-branch" data-workflow-notice={notice.code}>
		<span class="wflabel">Answer:</span> {d.answer}{#if d.next_step}, <span class="wflabel">next:</span> {d.next_step}{:else}, {d.branch ? 'the branch ends' : 'the run ends'}{/if}{#if d.branch}{' '}({branchName(d.branch)}){/if}
	</p>
{:else if notice.code === 'workflow_approval_needed'}
	<p class="wfbranch wfapproval" data-testid="workflow-approval-needed" data-workflow-notice={notice.code}>
		<span class="wflabel">Waiting for approval:</span> {d.step}{#if d.message}, {d.message}{/if}
	</p>
{:else if notice.code === 'workflow_approval_answered'}
	<p class="wfbranch" data-testid="workflow-approval-answered" data-workflow-notice={notice.code}>
		<span class="wflabel">Approval answered:</span> {d.answer}{#if d.answered_by} <span class="wflabel">by</span> {d.answered_by}{/if}
	</p>
{:else}
	<section class="wfcard" data-testid={notice.code === 'workflow_run_started' ? 'workflow-run-start' : 'workflow-run-end'} data-workflow-notice={notice.code}>
		<h3>{notice.code === 'workflow_run_started' ? 'Workflow run started' : d.outcome === 'failed' ? 'Workflow run failed' : d.outcome === 'cancelled' ? 'Workflow run cancelled' : 'Workflow run finished'}{#if d.workflow}: {d.workflow}{/if}</h3>
		{#if notice.code === 'workflow_run_started'}
			{#if d.inputs?.length}
				<dl class="wfinputs" data-testid="workflow-inputs">
					{#each d.inputs as i (i.label)}
						<dt>{i.label}</dt>
						<dd>{i.value}</dd>
					{/each}
				</dl>
			{:else}
				<p class="wfnone">No inputs.</p>
			{/if}
		{:else}
			<p data-testid="workflow-outcome">Outcome: {d.outcome ?? 'finished'}{#if d.steps_run}, {d.steps_run} {d.steps_run === 1 ? 'step' : 'steps'} run{/if}</p>
			{#if d.reason}<p data-testid="workflow-reason">Reason: {d.reason}</p>{/if}
		{/if}
	</section>
{/if}

<style>
	.wfstep {
		margin: 0.5rem 0 0.25rem;
		font-size: 1rem;
		border-bottom: 1px solid var(--tone-teal, currentColor);
	}
	.wfbranch {
		margin: 0.1rem 0 0.1rem 1rem;
		overflow-wrap: anywhere;
	}
	.wflabel {
		font-weight: 600;
	}
	.wfcard {
		border: 1px solid var(--tone-teal, currentColor);
		border-radius: 0.5rem;
		padding: 0.5rem 0.75rem;
		margin: 0.5rem 0;
	}
	.wfcard h3,
	.wfcard p {
		margin: 0.1rem 0;
	}
	.wfcard h3 {
		font-size: 1rem;
	}
	.wfinputs {
		display: grid;
		grid-template-columns: max-content 1fr;
		gap: 0.1rem 0.75rem;
		margin: 0.25rem 0 0;
	}
	.wfinputs dt {
		font-weight: 600;
	}
	.wfinputs dd {
		margin: 0;
		white-space: pre-wrap;
		overflow-wrap: anywhere;
	}
</style>
