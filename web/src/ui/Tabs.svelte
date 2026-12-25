<script lang="ts">
  import { param, setParam } from '../lib/router.svelte.ts';

  // Tabs kept in the address, so Back and a shared link land on the same one.
  let { label, name = 'bagian', tabs }: { label: string; name?: string; tabs: [string, string][] } = $props();
</script>

<nav aria-label={label} class="-mx-4 mb-6 overflow-x-auto px-4 [scrollbar-width:none] sm:mx-0 sm:px-0">
  <ul class="flex w-max gap-0.5 rounded-full bg-fill p-1 max-sm:min-w-full">
    {#each tabs as [value, text] (value)}
      <li class="grow"><button class="min-h-10 w-full rounded-full px-4 whitespace-nowrap {param(name) === value ? 'bg-raised font-semibold text-ink shadow-[0_1px_4px_rgb(0_0_0/0.14)] dark:bg-edge/60' : 'text-soft hover:text-ink'}" aria-current={param(name) === value ? 'true' : undefined} onclick={() => setParam(name, value)}>{text}</button></li>
    {/each}
  </ul>
</nav>
