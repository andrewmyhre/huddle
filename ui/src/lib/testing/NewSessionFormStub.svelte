<script lang="ts">
	// A stand-in for NewSessionForm in NewSessionPane's own test: it only reports the organization it was given.
	let { organization = null }: { organization?: { id: string; name: string } | null } = $props();
</script>

<p data-testid="form-org">{organization?.id ?? 'none'}</p>
