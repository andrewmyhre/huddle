<script lang="ts">
	import { tick, type Snippet } from 'svelte';
	import { addPick, insertMention, mentionTrigger, suggest, type Mention, type MentionCandidate } from '$lib/mentions';
	import type { AttachmentTray } from './attachmentTray.svelte';
	import { MAX_WALK, filesFromDrop, filesFromPaste, hasFiles } from './dropFiles';
	import { formatSize } from '$lib/files';
	import MessageEditor from './MessageEditor.svelte';
	import AttachmentSupportNote from './AttachmentSupportNote.svelte';
	import FileTypeIcon from '../FileTypeIcon.svelte';
	import { attachmentKind } from '$lib/attachmentFiles';
	import type { InputSupport } from '$lib/modelInput';

	/**
	 * The message field shared by the follow-up box and the new-session form (IMM-2418): the field and its
	 * action button (Send, Start) on one row, the button at the right and aligned to the bottom of a growing
	 * editor, and an options cog inside the field's right edge that opens the options panel below the row.
	 */
	let {
		label,
		value = $bindable(''),
		rows = 2,
		disabled = false,
		onkeydown,
		actionLabel,
		actionName,
		onaction,
		actionDisabled = false,
		showOptions = true,
		optionsInvalid = false,
		optionsOpen = $bindable(false),
		options,
		action,
		ring,
		optionsLabel = 'Options',
		tray,
		inputSupport,
		attachLocked = false,
		placeholder,
		inline = false,
		mentionCandidates,
		mentioned = $bindable([]),
		mentionError = '',
		onmentionopen
	}: {
		label: string;
		value: string;
		rows?: number;
		disabled?: boolean;
		onkeydown?: (e: KeyboardEvent) => void;
		actionLabel: string;
		/** The button's accessible name when it is longer than its visible text. */
		actionName?: string;
		onaction: () => void;
		actionDisabled?: boolean;
		showOptions?: boolean;
		/** An option field is invalid: the panel opens so the message is not hidden behind the cog. */
		optionsInvalid?: boolean;
		options?: Snippet;
		/** Takes Send's place (IMM-3104: Stop while the agent works). The button is the snippet's own. */
		action?: Snippet;
		/** A fraction 0 to 1 drawn as a thin ring around the action button (IMM-3104: how full the context is). Drawing only: the figure is in the options. */
		ring?: number | null;
		/** The cog's accessible name. */
		optionsLabel?: string;
		/** Whether the options panel is open; bindable so the page can open it (IMM-2781). */
		optionsOpen?: boolean;
		/** The pending attachments (IMM-2433): when given, the field has a paperclip and the thumbnails show above it. */
		tray?: AttachmentTray;
		/** What the session's model takes as input (IMM-2718): an image or PDF it cannot read is noted under the thumbnails. */
		inputSupport?: InputSupport;
		/** A send is in flight: the tray belongs to it, so the paperclip is off. */
		attachLocked?: boolean;
		/** The field's placeholder: "Message to resume" on a dormant session (IMM-2490). */
		placeholder?: string;
		/**
		 * The minimal form (IMM-2586): one line that grows with its text, Send as an icon inside the field's right
		 * edge, and the label read by screen readers only, at every width. The new-session form keeps the full form.
		 */
		inline?: boolean;
		/**
		 * The people an `@` may offer (IMM-2608). Left out, the field has no suggestions. Picking one writes `@Name ` and adds
		 * them to `mentioned`, which the caller sends as the message's mentions while that text stands.
		 */
		mentionCandidates?: MentionCandidate[];
		mentioned?: Mention[];
		/** Why the people could not be read; shown with the list, and the next `@` asks again. */
		mentionError?: string;
		/** The person typed an `@`: a chance to load the candidates. May be called often, so it should be cheap when loaded. */
		onmentionopen?: () => void;
	} = $props();

	const id = $props.id();
	const panelId = `${id}-options`;

	$effect(() => {
		if (optionsInvalid) optionsOpen = true;
	});

	// The field is a WYSIWYG editor (IMM-2950); inline, it is one line that grows with its text, up to its max-height (IMM-2586).
	let field: HTMLElement | undefined = $state();

	// ---- @mention suggestions (IMM-2608): the combobox pattern on the editor, a listbox above it ----
	const listId = `${id}-mentions`;
	const optionId = (i: number) => `${id}-mention-${i}`;
	// The text of the caret's line before the caret, which the editor reports (IMM-2951): the `@` is read from it, wherever in the message the caret is.
	let before = $state('');
	let editor: MessageEditor | undefined = $state();
	let active = $state(0);
	// The `@` whose list the person closed with Escape; it stays closed until they type a different one.
	let dismissed: number | null = $state(null);
	let pickedNote = $state('');
	const trigger = $derived(mentionCandidates !== undefined && !disabled ? mentionTrigger(before, before.length) : null);
	const matches = $derived(trigger && trigger.start !== dismissed ? suggest(mentionCandidates ?? [], trigger.query) : []);
	const listOpen = $derived(matches.length > 0);
	// A boolean, so the effect runs when an `@` opens and not each time the candidates or the query change.
	const triggered = $derived(trigger !== null);
	const problem = $derived(triggered && trigger && trigger.start !== dismissed && !listOpen ? mentionError : '');
	const matchKey = $derived(matches.map((m) => m.id).join(','));
	const announcement = $derived(
		problem
			? problem
			: listOpen
			? `${matches.length} ${matches.length === 1 ? 'person' : 'people'} to mention. Use the up and down arrow keys, then Enter to choose.`
			: pickedNote
	);

	$effect(() => {
		if (triggered) onmentionopen?.();
		else if (dismissed !== null) dismissed = null;
	});
	$effect(() => {
		void matchKey;
		active = 0;
	});

	function typed() {
		pickedNote = '';
	}

	function note(c: MentionCandidate): string {
		return c.state === 'none' ? 'Will be invited' : c.state === 'invited' ? 'Invited' : 'In this session';
	}

	async function choose(c: MentionCandidate) {
		if (!editor) return;
		// A tap during an IME composition: let the composition commit first, then pick against the text it left (never over it).
		if (await editor.settleComposition()) await tick();
		const t = trigger;
		if (!t) return;
		// The typed `@query` is replaced where the caret is, in the editor, so a mention goes mid-paragraph as well as at the end, and undo takes it back.
		const r = insertMention(before, t, before.length, c.name);
		if (!editor.replaceBeforeCaret(before.length - t.start, r.text.slice(t.start, r.caret))) return;
		mentioned = addPick(mentioned, { id: c.id, name: c.name });
		// The text after the pick still reads as an `@` with a query ("@Ada Lovelace "): keep the list shut for it.
		dismissed = t.start;
		pickedNote = c.state === 'none' ? `Mentioned ${c.name}. They will be invited when you send.` : `Mentioned ${c.name}. They will be notified when you send.`;
		await tick();
		field?.focus();
	}

	function keydown(e: KeyboardEvent) {
		if (listOpen && trigger && !e.isComposing && e.keyCode !== 229) {
			if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
				e.preventDefault();
				active = (active + (e.key === 'ArrowDown' ? 1 : matches.length - 1)) % matches.length;
				return;
			}
			if ((e.key === 'Enter' || e.key === 'Tab') && !e.shiftKey) {
				e.preventDefault();
				void choose(matches[active] ?? matches[0]);
				return;
			}
			if (e.key === 'Escape') {
				// Closes the list only, not a dialog the composer sits in.
				e.preventDefault();
				e.stopPropagation();
				dismissed = trigger.start;
				return;
			}
		}
		onkeydown?.(e);
	}

	let picker: HTMLInputElement | undefined = $state();
	function picked() {
		if (!picker || !tray || attachLocked) return;
		tray.add(Array.from(picker.files ?? []));
		// The same file can be picked again after it was removed.
		picker.value = '';
	}

	// IMM-2717: drop and paste feed the same tray.add() as the paperclip.
	const canAttach = $derived(!!tray && !attachLocked && !disabled);
	let dragDepth = $state(0);
	const dragging = $derived(canAttach && dragDepth > 0);
	function dragEnter(e: DragEvent) {
		if (!canAttach || !hasFiles(e.dataTransfer)) return;
		e.preventDefault();
		dragDepth++;
	}
	function dragOver(e: DragEvent) {
		if (!canAttach || !hasFiles(e.dataTransfer)) return;
		e.preventDefault();
		if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
	}
	function dragLeave(e: DragEvent) {
		if (!canAttach || !hasFiles(e.dataTransfer)) return;
		dragDepth = Math.max(0, dragDepth - 1);
	}
	async function dropped(e: DragEvent) {
		if (!hasFiles(e.dataTransfer)) return;
		e.preventDefault();
		e.stopPropagation();
		dragDepth = 0;
		if (!canAttach || !tray || !e.dataTransfer) return;
		const { files, folders, truncated } = await filesFromDrop(e.dataTransfer);
		if (!tray || attachLocked || disabled) return;
		tray.add(files, folders);
		if (truncated) tray.notice = `${tray.notice ? tray.notice + ' ' : ''}Only the first ${MAX_WALK} files in the folder were read.`;
	}
	/** A file drag anywhere else on the page must not make the browser open the file. */
	function pageGuard(e: DragEvent) {
		if (tray && hasFiles(e.dataTransfer)) e.preventDefault();
		if (e.type === 'drop') dragDepth = 0;
	}
	function pasted(e: ClipboardEvent) {
		if (!canAttach || !tray) return;
		const files = filesFromPaste(e.clipboardData);
		if (files.length === 0) return;
		e.preventDefault();
		tray.add(files);
	}

	/** What a screen reader hears about the uploads: the counts, not each file's progress. */
	const status = $derived(
		!tray || tray.items.length === 0
			? ''
			: tray.uploading > 0
				? `Uploading ${tray.uploading} of ${tray.items.length} ${tray.items.length === 1 ? 'file' : 'files'}.`
				: tray.failed > 0
					? `${tray.failed} ${tray.failed === 1 ? 'file' : 'files'} did not upload.`
					: `${tray.items.length} ${tray.items.length === 1 ? 'file' : 'files'} attached.`
	);
</script>

<svelte:window ondragover={pageGuard} ondrop={pageGuard} ondragend={() => (dragDepth = 0)} />
<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
	class="composer"
	class:inline
	class:dragging
	data-testid="composer"
	ondragenter={dragEnter}
	ondragover={dragOver}
	ondragleave={dragLeave}
	ondrop={dropped}
>
	{#if dragging}<div class="drop" data-testid="drop-target" aria-hidden="true">Drop files to attach</div>{/if}
	<label class="lbl" for="{id}-field">{label}</label>
	{#if tray}
		<div class="sr" role="status" aria-live="polite" data-testid="attach-status">{status}</div>
		{#if tray.items.length > 0}
			<ul class="thumbs" aria-label="Attachments">
				{#each tray.items as item (item.id)}
					<li class="thumb" class:err={item.status === 'error'} aria-busy={item.status === 'uploading'}>
						<span class="pic" aria-hidden="true">
							{#if item.preview}
								<img src={item.preview} alt="" />
							{:else}
								<FileTypeIcon kind={attachmentKind(item.name, item.file.type)} />
							{/if}
							{#if item.status === 'uploading'}<span class="spin"></span>{/if}
						</span>
						<span class="meta">
							<span class="nm" title={item.name}>{item.name}</span>
							<span class="sz">{item.status === 'uploading' ? 'Uploading…' : formatSize(item.size)}</span>
						</span>
						{#if item.status === 'error'}
							<span class="problem" role="alert">{item.name}: {item.error}</span>
							<button type="button" class="mini" onclick={() => tray.retry(item.id)} aria-label="Retry {item.name}">Retry</button>
						{/if}
						<button type="button" class="x" onclick={() => tray.remove(item.id)} aria-label="Remove {item.name}">
							<svg viewBox="0 0 24 24" width="16" height="16" aria-hidden="true" focusable="false"><path d="M6 6l12 12M18 6L6 18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" /></svg>
						</button>
					</li>
				{/each}
			</ul>
		{/if}
		{#if tray.notice}<p class="notice" role="alert">{tray.notice}</p>{/if}
		{#if inputSupport}<AttachmentSupportNote {tray} support={inputSupport} />{/if}
	{/if}
	{#if listOpen}
		<ul class="mentions" id={listId} role="listbox" aria-label="People to mention" data-testid="mention-list">
			{#each matches as c, i (c.id)}
				<!-- Pointer picking only: the keyboard works from the editor (aria-activedescendant), and mousedown is held so the field keeps its focus and an on-screen keyboard stays up. -->
				<!-- svelte-ignore a11y_click_events_have_key_events -->
				<li
					id={optionId(i)}
					role="option"
					aria-selected={i === active}
					class="mention-option"
					class:on={i === active}
					class:invite={c.state === 'none'}
					onmousedown={(e) => e.preventDefault()}
					onclick={() => void choose(c)}
				>
					<span class="mention-name">{c.name}</span>
					<span class="mention-note">{note(c)}</span>
				</li>
			{/each}
		</ul>
	{/if}
	{#if problem}<p class="mention-problem" role="status" data-testid="mention-problem">{problem}</p>{/if}
	<div class="row" class:inline>
		<div class="box" class:withclip={!!tray}>
			<!-- With suggestions the field stays a multiline textbox that announces a popup: the focus stays in it and aria-activedescendant names the highlighted option. -->
			<MessageEditor
				bind:this={editor}
				bind:value
				bind:field
				{id}
				{label}
				{rows}
				{inline}
				{disabled}
				{placeholder}
				onkeydown={keydown}
				onpaste={pasted}
				oninput={typed}
				onselection={(b) => (before = b)}
				aria={{
					'aria-autocomplete': mentionCandidates ? 'list' : undefined,
					'aria-haspopup': mentionCandidates ? 'listbox' : undefined,
					'aria-expanded': mentionCandidates ? listOpen : undefined,
					'aria-controls': mentionCandidates && listOpen ? listId : undefined,
					'aria-activedescendant': listOpen ? optionId(active) : undefined
				}}
			/>
			{#if mentionCandidates}
				<div class="sr" role="status" aria-live="polite" data-testid="mention-status">{announcement}</div>
			{/if}
			{#if tray}
				<input bind:this={picker} type="file" multiple hidden tabindex="-1" aria-hidden="true" data-testid="attach-input" onchange={picked} />
				<button type="button" class="clip" aria-label="Attach files" disabled={disabled || attachLocked} onclick={() => picker?.click()}>
					<svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" focusable="false">
						<path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" d="m21 11-8.5 8.5a5 5 0 0 1-7-7L14 4a3.3 3.3 0 0 1 4.7 4.7l-8.6 8.6a1.7 1.7 0 0 1-2.4-2.4L15 7" />
					</svg>
				</button>
			{/if}
			{#if showOptions}
				<button
					type="button"
					class="cog"
					aria-label={optionsLabel}
					aria-expanded={optionsOpen}
					aria-controls={panelId}
					onclick={() => (optionsOpen = !optionsOpen)}
				>
					<svg viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" focusable="false">
						<path
							fill="none"
							stroke="currentColor"
							stroke-width="1.8"
							stroke-linecap="round"
							stroke-linejoin="round"
							d="M12 15.5a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7Zm7.4-2.5a7.6 7.6 0 0 0 0-2l2-1.5-2-3.4-2.4.9a7.5 7.5 0 0 0-1.7-1L15 3.5h-4l-.4 2.5a7.5 7.5 0 0 0-1.7 1l-2.4-.9-2 3.4 2 1.5a7.6 7.6 0 0 0 0 2l-2 1.5 2 3.4 2.4-.9a7.5 7.5 0 0 0 1.7 1l.4 2.5h4l.4-2.5a7.5 7.5 0 0 0 1.7-1l2.4.9 2-3.4-2-1.5Z"
						/>
					</svg>
				</button>
			{/if}
		</div>
		{#snippet sendButton()}
			<!-- IMM-2574: on a phone a Send is an icon; its name stays the accessible name (aria-label) and the visible text is hidden. -->
			<button type="button" class="button primary send" class:iconic={actionLabel === 'Send' || actionLabel === 'Sending…'} aria-label={actionName ?? actionLabel} onclick={onaction} disabled={actionDisabled}>
				<svg class="send-icon" viewBox="0 0 24 24" width="20" height="20" aria-hidden="true" focusable="false"
					><path fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" d="M4 12 20 4l-4 16-4-7z" /></svg
				>
				<span class="send-text">{actionLabel}</span>
			</button>
		{/snippet}
		{#if action || (ring !== null && ring !== undefined)}
			<!-- The action's own box (IMM-3104): Stop in Send's place, and the context ring around either. -->
			<span class="act" class:ringed={ring !== null && ring !== undefined} style:--ring="{Math.round(Math.min(Math.max(ring ?? 0, 0), 1) * 360)}deg" data-testid="composer-action">
				{#if action}{@render action()}{:else}{@render sendButton()}{/if}
			</span>
		{:else}
			{@render sendButton()}
		{/if}
	</div>
	{#if tray?.hold}<p class="hold" data-testid="attach-hold">{tray.hold}</p>{/if}
	{#if showOptions && options}
		<div class="panel" id={panelId} hidden={!optionsOpen}>
			{@render options()}
		</div>
	{/if}
</div>

<style>
	/* The action button's wrapper (IMM-3104): plain, unless a ring marks the context's fill around it. */
	.act {
		display: inline-flex;
		flex: none;
		border-radius: 0.6rem;
	}

	.act.ringed {
		padding: 2px;
		background: conic-gradient(var(--accent) var(--ring), var(--divider) 0);
	}

	.composer {
		position: relative;
		display: grid;
		gap: 0.25rem;
		min-width: 0;
	}

	.composer.dragging {
		outline: 2px dashed var(--accent);
		outline-offset: 2px;
		border-radius: 0.5rem;
	}
	.drop {
		position: absolute;
		inset: 0;
		z-index: 5;
		display: flex;
		align-items: center;
		justify-content: center;
		font-weight: 600;
		background: color-mix(in srgb, var(--accent) 14%, var(--surface));
		border-radius: 0.5rem;
		pointer-events: none;
	}

	.lbl {
		font-size: 0.9rem;
		font-weight: 600;
	}

	/* Send sits at the bottom of the row, so it stays beside the last line of a growing field. */
	.row {
		display: flex;
		align-items: flex-end;
		gap: 0.5rem;
		min-width: 0;
	}

	.box {
		position: relative;
		flex: 1 1 0;
		min-width: 0;
	}

	/* The editor's right padding keeps text from running under the buttons inside the field's edge (MessageEditor reads --editor-pr). */
	.box {
		--editor-pr: 3.25rem;
	}

	.box.withclip {
		--editor-pr: 6.25rem;
	}

	/* The suggestions sit in the flow above the field, inside the follow-up box (which scrolls on a phone), so no ancestor clips them; they scroll inside themselves. */
	.mentions {
		margin: 0;
		padding: 0.25rem;
		list-style: none;
		max-height: min(40dvh, 16rem);
		overflow-y: auto;
		box-sizing: border-box;
		border: var(--edge-width) solid var(--border);
		border-radius: 0.5rem;
		background: var(--surface-raised);
		color: inherit;
		box-shadow: 0 4px 16px var(--shadow), var(--shadow-card);
	}

	.mention-problem {
		margin: 0;
		font-size: var(--text-s, 0.85rem);
		color: var(--red);
	}

	.mention-option {
		display: flex;
		align-items: baseline;
		justify-content: space-between;
		gap: 0.75rem;
		min-height: var(--touch, 44px);
		padding: 0.4rem 0.6rem;
		box-sizing: border-box;
		border-radius: 0.35rem;
		cursor: pointer;
	}

	.mention-option.on {
		background: var(--selected);
		outline: 2px solid var(--focus-ring);
		outline-offset: -2px;
	}

	.mention-name {
		min-width: 0;
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
	}

	.mention-note {
		flex: none;
		font-size: var(--text-s, 0.85rem);
		color: var(--ink-dim);
	}

	.mention-option.invite .mention-note {
		color: inherit;
		font-weight: 600;
	}

	/* Beside the cog, inside the field's right edge. */
	.clip {
		position: absolute;
		top: 0.15rem;
		right: calc(var(--touch, 44px) + 0.15rem);
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: var(--touch, 44px);
		height: var(--touch, 44px);
		padding: 0;
		border: none;
		border-radius: 0.35rem;
		background: transparent;
		color: var(--ink-dim);
		cursor: pointer;
	}

	.clip:hover {
		color: inherit;
		background: color-mix(in srgb, currentColor 10%, transparent);
	}

	.clip[disabled] {
		opacity: 0.5;
		cursor: not-allowed;
	}

	.sr {
		position: absolute;
		width: 1px;
		height: 1px;
		margin: -1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}

	.thumbs {
		list-style: none;
		margin: 0;
		padding: 0;
		display: flex;
		flex-wrap: wrap;
		gap: 0.4rem;
	}

	.thumb {
		position: relative;
		display: flex;
		flex-wrap: wrap;
		align-items: center;
		gap: 0.4rem;
		max-width: 100%;
		min-width: 0;
		padding: 0.25rem 0.25rem 0.25rem 0.3rem;
		border: var(--edge-width) solid var(--border);
		box-shadow: var(--shadow-card);
		border-radius: 0.35rem;
	}

	.thumb.err {
		border-color: var(--red);
	}

	.pic {
		position: relative;
		flex: none;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: 40px;
		height: 40px;
		overflow: hidden;
		border-radius: 0.25rem;
		background: color-mix(in srgb, currentColor 8%, transparent);
		color: var(--ink-dim);
	}

	.pic img {
		width: 100%;
		height: 100%;
		object-fit: cover;
	}

	.spin {
		position: absolute;
		inset: 0;
		background: color-mix(in srgb, var(--page) 55%, transparent);
	}

	.spin::after {
		content: '';
		position: absolute;
		inset: 10px;
		border: 2px solid currentColor;
		border-top-color: transparent;
		border-radius: 50%;
		animation: spin 0.8s linear infinite;
	}

	@keyframes spin {
		to {
			transform: rotate(360deg);
		}
	}

	@media (prefers-reduced-motion: reduce) {
		.spin::after {
			animation: none;
		}
	}

	.meta {
		display: grid;
		min-width: 0;
		max-width: 11rem;
	}

	.nm {
		overflow: hidden;
		text-overflow: ellipsis;
		white-space: nowrap;
		font-size: 0.9rem;
	}

	.sz {
		font-size: var(--text-s, 0.85rem);
		color: var(--ink-dim);
	}

	.x,
	.mini {
		font: inherit;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		min-width: var(--touch, 44px);
		min-height: var(--touch, 44px);
		padding: 0 0.4rem;
		border: none;
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.x:hover,
	.mini:hover {
		background: color-mix(in srgb, currentColor 10%, transparent);
	}

	.problem,
	.notice {
		flex-basis: 100%;
		margin: 0;
		color: var(--red);
		font-size: var(--text-s, 0.85rem);
	}

	.hold {
		margin: 0;
		color: var(--ink-dim);
		font-size: var(--text-s, 0.85rem);
	}

	/* Inside the field's right edge; the editor's right padding keeps text from running under it. */
	.cog {
		position: absolute;
		top: 0.15rem;
		right: 0.15rem;
		display: inline-flex;
		align-items: center;
		justify-content: center;
		width: var(--touch, 44px);
		height: var(--touch, 44px);
		padding: 0;
		border: none;
		border-radius: 0.35rem;
		background: transparent;
		color: var(--ink-dim);
		cursor: pointer;
	}

	.cog:hover,
	.cog[aria-expanded='true'] {
		color: inherit;
		background: color-mix(in srgb, currentColor 10%, transparent);
	}

	.button {
		font: inherit;
		padding: 0.4rem 0.8rem;
		border: var(--edge-control) solid var(--border);
		border-radius: 0.35rem;
		background: transparent;
		color: inherit;
		cursor: pointer;
	}

	.button[disabled] {
		opacity: 0.5;
		cursor: not-allowed;
	}

	/* A solid fill: "background: currentColor" resolved against this button's own white text. */
	.button.primary {
		background: var(--accent);
		color: var(--text-on-accent);
		border-color: transparent;
	}

	.send {
		flex: none;
		min-height: var(--touch, 44px);
		min-width: var(--touch, 44px);
	}

	.send-icon {
		display: none;
	}

	.panel {
		margin-top: 0.25rem;
	}

	.panel[hidden] {
		display: none;
	}

	/* A phone: 16px fields so iOS does not zoom on focus. Send stays beside the field, 44px tall. */
	/* IMM-2586, the inline form: a one-line field that grows, Send inside its right edge, no visible label. */
	.composer.inline .lbl {
		position: absolute;
		width: 1px;
		height: 1px;
		margin: -1px;
		padding: 0;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
		border: 0;
	}

	.row.inline {
		position: relative;
	}

	.row.inline .box {
		--editor-pr: calc(var(--touch, 44px) * 2 + 0.3rem);
	}

	.row.inline .box.withclip {
		--editor-pr: calc(var(--touch, 44px) * 3 + 0.45rem);
	}

	.row.inline .box .cog {
		right: calc(var(--touch, 44px) + 0.15rem);
		top: 0;
	}

	.row.inline .box .clip {
		right: calc(var(--touch, 44px) * 2 + 0.15rem);
		top: 0;
	}

	.row.inline .send {
		position: absolute;
		right: 0.15rem;
		bottom: 0.15rem;
		padding: 0;
		min-height: calc(var(--touch, 44px) - 0.3rem);
		min-width: calc(var(--touch, 44px) - 0.3rem);
		border-radius: 50%;
	}

	.row.inline .send.iconic .send-text {
		position: absolute;
		width: 1px;
		height: 1px;
		margin: -1px;
		overflow: hidden;
		clip-path: inset(50%);
		white-space: nowrap;
	}

	.row.inline .send.iconic .send-icon {
		display: block;
		margin: auto;
	}

	@media (max-width: 640px) {
		.send {
			padding-inline: 0.7rem;
		}

		/* IMM-2574: the "Follow-up" label is read by screen readers only; the field keeps it as its name (aria-label). */
		.lbl,
		.send.iconic .send-text {
			position: absolute;
			width: 1px;
			height: 1px;
			margin: -1px;
			padding: 0;
			overflow: hidden;
			clip-path: inset(50%);
			white-space: nowrap;
			border: 0;
		}

		.send.iconic .send-icon {
			display: block;
		}
	}
</style>
