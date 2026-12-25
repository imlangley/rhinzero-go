<script lang="ts">
  import { when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  let { id }: { id: string } = $props();
  const facts = resource<{ chat: string; key: string; value: string; at: number }[]>(() => `/users/${id}/facts`);
</script>

<Page title="Ingatan AI" back="/user/{id}" lead="Yang diingat AI tentang orang ini, per chat.">
  <Load from={facts}>
    {#snippet children(list)}
      {#if list.length}<dl class="rows">{#each list as f (f.chat + f.key)}<div class="py-2.5"><dt class="flex justify-between gap-4 text-soft"><span>{f.key} · {f.chat}</span><time class="num shrink-0">{when(f.at)}</time></dt><dd class="wrap-anywhere">{f.value}</dd></div>{/each}</dl>
      {:else}<p class="note">AI belum mengingat apa pun tentang orang ini.</p>{/if}
    {/snippet}
  </Load>
</Page>
