<script lang="ts">
  import type { Snippet } from 'svelte';
  import Icon from './Icon.svelte';

  let { title, back, lead, tools, wide = false, children }: { title: string; back?: string; lead?: string; tools?: Snippet; wide?: boolean; children: Snippet } = $props();
</script>

<svelte:head><title>{title} · Rhinzero</title></svelte:head>

<div class={wide ? 'max-w-[88rem]' : 'max-w-3xl'}>
  <header class="mb-6 flex flex-wrap items-center gap-x-3 gap-y-3">
    {#if back}<a class="btn btn-quiet btn-icon -ml-3 text-ink" href={back} aria-label="Kembali"><Icon name="back" /></a>{/if}
    <div class="min-w-0 grow">
      <h1 class="wrap-break-word">{title}</h1>
      {#if lead}<p class="mt-1 max-w-[65ch] text-soft">{lead}</p>{/if}
    </div>
    {#if tools}<div class="flex flex-wrap items-center gap-2">{@render tools()}</div>{/if}
  </header>
  {@render children()}
</div>
