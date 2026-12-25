<script lang="ts">
  import { number } from '../lib/format.ts';
  import type { Result } from '../lib/types.ts';

  // What came of a change to many, naming the ones that failed.
  let { list = $bindable(), what }: { list: Result[]; what: string } = $props();
  const failed = $derived(list.filter((r) => !r.ok));
</script>

{#if list.length}
  <div class="note mb-4 flex flex-wrap items-start gap-x-3" role="status">
    <div class="min-w-0 grow py-2.5"><p class="num">{number(list.length - failed.length)} dari {number(list.length)} {what} berhasil diubah.</p>
      {#if failed.length}<ul class="mt-1 text-ink">{#each failed as r (r.id)}<li class="wrap-anywhere">{r.name || 'Tanpa nama'}: {r.error}</li>{/each}</ul>{/if}</div>
    <button class="btn btn-quiet" onclick={() => (list = [])}>Tutup</button>
  </div>
{/if}
