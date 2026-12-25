<script lang="ts">
  import { act, toast } from '../../lib/actions.svelte.ts';
  import { get, send } from '../../lib/api.ts';
  import type { About } from '../../lib/types.ts';
  import { menu } from './menu.ts';
  import Icon from '../../ui/Icon.svelte';
  import Page from '../../ui/Page.svelte';

  let waiting = $state('');
  const pause = (ms: number) => new Promise((r) => setTimeout(r, ms));

  async function restart() {
    let before = 0;
    const ok = await act({ title: 'Restart bot?', detail: 'Bot mati sekitar 10 sampai 30 detik. Unduhan, obrolan AI, dan siaran yang sedang jalan ikut berhenti.', label: 'Restart', word: 'RESTART', done: 'Bot sedang dimatikan.', run: async (o) => { before = (await send<{ startedAt: number }>('POST', '/restart', undefined, o)).startedAt; } });
    if (!ok) return;
    waiting = 'Bot sedang dinyalakan ulang. Halaman ini menunggu sendiri.';
    for (const end = Date.now() + 120_000; Date.now() < end; ) {
      await pause(2000);
      try {
        if ((await get<About>('/about')).started !== before) {
          waiting = '';
          toast('Bot sudah menyala lagi.');
          return;
        }
      } catch { /* still down */ }
    }
    waiting = 'Bot belum menjawab setelah 2 menit. Periksa lewat SSH.';
  }
</script>

<Page title="Sistem">
  <ul class="rows">
    {#each menu as m (m.path)}
      <li><a class="row" href={m.path}><span class="min-w-0 grow"><span class="block font-medium">{m.name}</span><span class="block text-soft">{m.about}</span></span><Icon name="next" /></a></li>
    {/each}
  </ul>
  <section class="mt-8" aria-labelledby="restart">
    <h2 id="restart">Restart bot</h2>
    <p class="mb-3 text-soft">Untuk memakai setelan yang baru berlaku setelah restart. Paling banyak 2 kali dalam 10 menit.</p>
    {#if waiting}<p class="note" role="status">{waiting}</p>{:else}<button class="btn btn-bad" onclick={restart}>Restart bot</button>{/if}
  </section>
</Page>
