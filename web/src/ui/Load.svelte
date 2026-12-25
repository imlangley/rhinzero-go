<script lang="ts" generics="T">
  import type { Snippet } from 'svelte';
  import { when } from '../lib/format.ts';
  import type { Resource } from '../lib/resource.svelte.ts';
  import Icon from './Icon.svelte';

  let { from, rows = 5, children }: { from: Resource<T>; rows?: number; children: Snippet<[T]> } = $props();
</script>

{#if from.data !== undefined}
  {#if from.error}
    <p class="note mb-4 flex flex-wrap items-center gap-x-3" role="status">
      <span class="grow">Data dari {when(from.at)}. {from.error.message}</span>
      <button class="btn btn-quiet" onclick={() => from.reload()}>Coba lagi</button>
    </p>
  {/if}
  {@render children(from.data)}
{:else if from.error}
  <div class="flex flex-col items-start gap-3 border-y border-line py-6" role="alert">
    <p class="flex items-start gap-2"><span class="mt-0.5 text-bad"><Icon name="alert" /></span>{from.error.message}</p>
    <button class="btn" onclick={() => from.reload()}><Icon name="reload" />Coba lagi</button>
  </div>
{:else}
  <div class="rows" aria-busy="true" aria-label="Memuat">
    {#each { length: rows }, i}
      <div class="row"><span class="bone h-4 {['w-2/5', 'w-3/5', 'w-1/2'][i % 3]}"></span><span class="bone ml-auto h-4 w-12"></span></div>
    {/each}
  </div>
{/if}
