<script lang="ts">
  import { param, setParam } from '../lib/router.svelte.ts';

  let { label, name, options }: { label: string; name: string; options: [string, string][] } = $props();
</script>

<label class="min-w-24 max-sm:shrink-0 max-sm:grow"><span class="sr-only">{label}</span>
  <select class="field rounded-full font-medium" value={param(name)} onchange={(e) => setParam(name, e.currentTarget.value)}>
    {#each options as [value, text] (value)}<option {value}>{text}</option>{/each}
  </select></label>
