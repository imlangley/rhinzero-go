<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send, type CallOptions } from '../../lib/api.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import Load from '../../ui/Load.svelte';

  type List = 'welcome' | 'leave';
  const lists: [List, string, string][] = [['welcome', 'Sambutan', 'Satu dipilih acak saat ada anggota baru.'], ['leave', 'Perpisahan', 'Satu dipilih acak saat ada yang keluar.']];
  const page = resource<Record<List, string[]>>(() => '/notice-audio');
  let links = $state<Record<List, string>>({ welcome: '', leave: '' });
  const name = (url: string) => { try { const u = new URL(url); return u.host + u.pathname; } catch { return url; } };
  const write = (method: string, list: List, url: string) => (o: CallOptions) => send(method, '/notice-audio', { list, url }, o);

  async function add(e: SubmitEvent, list: List) {
    e.preventDefault();
    if (await act({ label: 'Tambah', done: 'Audio ditambah.', run: write('POST', list, links[list].trim()) })) links[list] = '';
    await page.reload();
  }
  async function drop(list: List, url: string) {
    await act({ label: 'Hapus', done: 'Audio dihapus.', run: write('DELETE', list, url), undo: async (o) => { await write('POST', list, url)(o); await page.reload(); } });
    await page.reload();
  }
</script>

<div class="flex max-w-3xl flex-col gap-8">
  <Load from={page}>
    {#snippet children(d)}
      {#each lists as [list, title, hint] (list)}
        <section aria-labelledby="a-{list}">
          <h2 id="a-{list}">{title}</h2>
          <p class="mb-3 text-soft">{hint} {d[list].length} dari 32.</p>
          {#if d[list].length}
            <ul class="rows mb-3">
              {#each d[list] as url, i (i + url)}<li class="row"><span class="min-w-0 grow truncate" title={url}>{name(url)}</span><a class="btn" href={url} target="_blank" rel="noopener noreferrer">Putar</a><button class="btn btn-bad" onclick={() => drop(list, url)}>Hapus</button></li>{/each}
            </ul>
          {/if}
          <form class="flex gap-2" onsubmit={(e) => add(e, list)}><input class="field" type="url" aria-label="Tautan audio {title.toLowerCase()}" placeholder="https://…/audio.mp3" bind:value={links[list]} autocomplete="off" required /><button class="btn" disabled={!links[list].trim()}>Tambah</button></form>
        </section>
      {/each}
      <p class="text-soft">Mau memakai rekaman sendiri? Di WhatsApp, balas audionya dengan .setdata audio welcome.</p>
    {/snippet}
  </Load>
</div>
