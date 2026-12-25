<script lang="ts">
  import { param, setParam } from '../lib/router.svelte.ts';

  // Tabs kept in the address, so Back and a shared link land on the same one.
  let { label, name = 'bagian', tabs }: { label: string; name?: string; tabs: [string, string][] } = $props();
</script>

<nav aria-label={label} class="-mx-4 mb-6 overflow-x-auto px-4 sm:mx-0 sm:px-0">
  <ul class="flex w-max min-w-full gap-1 border-b border-line">
    {#each tabs as [value, text] (value)}
      <li><button class="-mb-px min-h-11 border-b-2 px-3 whitespace-nowrap {param(name) === value ? 'border-accent font-semibold text-accent' : 'border-transparent text-soft hover:text-ink'}" aria-current={param(name) === value ? 'true' : undefined} onclick={() => setParam(name, value)}>{text}</button></li>
    {/each}
  </ul>
</nav>
