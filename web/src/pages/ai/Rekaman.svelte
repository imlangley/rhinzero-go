<script lang="ts">
  import { when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  let { id }: { id: string } = $props();
  type Item = { at: string; type: string; command?: string; text?: string; quote?: string; outcome?: string; error?: string; truncated?: boolean };
  const records = resource<{ enabled: boolean; list: Item[] }>(() => `/chats/${id}/records`);
  const kinds: Record<string, string> = { inbound: 'Masuk', outbound: 'Dikirim bot', runtime: 'Proses' };
</script>

<Page title="Rekaman" lead="Interaksi dengan bot 24 jam terakhir, paling banyak 200. Media tidak direkam.">
  <Load from={records}>
    {#snippet children(r)}
      {#if !r.enabled}<p class="note">Perekaman sedang mati (<code>DIAGNOSTIC_RECORDING</code>).</p>
      {:else if r.list.length}
        <ol class="rows">{#each r.list as e, i (i)}<li class="py-2.5"><p class="num flex flex-wrap gap-x-2 text-soft"><b class="font-medium text-ink">{kinds[e.type] ?? e.type}</b>{e.command ?? ''}<span class={e.error ? 'text-bad' : ''}>{e.outcome ?? ''}</span><time class="ml-auto">{when(Date.parse(e.at))}</time></p>
          {#if e.quote}<p class="text-soft wrap-anywhere">Membalas: {e.quote}</p>{/if}
          {#if e.text}<p class="max-w-[70ch] whitespace-pre-wrap wrap-anywhere">{e.text}{e.truncated ? '… (terpotong)' : ''}</p>{/if}
          {#if e.error}<p class="text-bad wrap-anywhere">{e.error}</p>{/if}</li>{/each}</ol>
      {:else}<p class="note">Tidak ada interaksi dalam 24 jam terakhir.</p>{/if}
    {/snippet}
  </Load>
</Page>
