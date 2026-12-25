<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { session } from '../../lib/session.svelte.ts';
  import type { PanelSession } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  const list = resource<PanelSession[]>(() => '/sessions');

  async function drop(s: PanelSession) {
    if (await act({ title: `Keluarkan ${s.device}?`, detail: 'Browser itu harus memasukkan password lagi.', label: 'Keluarkan', done: `${s.device} dikeluarkan.`, run: (o) => send('DELETE', `/sessions/${s.id}`, undefined, o) })) await list.reload();
  }
  async function dropAll() {
    if (await act({ title: 'Keluarkan semua perangkat?', detail: 'Termasuk browser ini. Semua harus masuk lagi.', label: 'Keluarkan semua', danger: true, done: 'Semua perangkat dikeluarkan.', run: (o) => send('DELETE', '/sessions/all', undefined, o) })) session.state = 'out';
  }
</script>

<Page title="Perangkat" back="/sistem" lead="Sesi habis setelah 12 jam tidak dipakai, paling lama 7 hari.">
  {#snippet tools()}<button class="btn btn-bad" onclick={dropAll}>Keluarkan semua</button>{/snippet}
  <Load from={list} rows={2}>
    {#snippet children(all)}
      <ul class="rows">
        {#each all as s (s.id)}
          <li class="row"><span class="grow"><span class="block font-medium">{s.device}</span><span class="num block text-soft">Masuk {when(s.created)}, terakhir dipakai {when(s.lastSeen)}</span></span>
            {#if s.current}<span class="tag tag-good">browser ini</span>{:else}<button class="btn" onclick={() => drop(s)}>Keluarkan</button>{/if}</li>
        {/each}
      </ul>
    {/snippet}
  </Load>
</Page>
