<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send, type CallOptions } from '../../lib/api.ts';
  import { number } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import Icon from '../../ui/Icon.svelte';
  import Load from '../../ui/Load.svelte';

  const page = resource<{ words: string[]; max: number }>(() => '/badwords');
  let text = $state('');
  let find = $state('');
  const list = $derived(page.data?.words.filter((w) => w.toLowerCase().includes(find.trim().toLowerCase())) ?? []);
  const fresh = $derived([...new Set(text.split(/[\n,]/).map((w) => w.trim()).filter((w) => w.length > 1))]);

  async function add(e: SubmitEvent) {
    e.preventDefault();
    let added = 0;
    const words = fresh;
    if (await act({ label: 'Tambah', done: 'Kata disimpan.', run: async (o) => { added = (await send<{ changed: number }>('POST', '/badwords', { words }, o)).changed; } }) && added) text = '';
    await page.reload();
  }
  async function drop(word: string) {
    const write = (method: string) => async (o: CallOptions) => { await send(method, '/badwords', { words: [word] }, o); };
    await act({ label: 'Hapus', done: `${word} dihapus.`, run: write('DELETE'), undo: async (o) => { await write('POST')(o); await page.reload(); } });
    await page.reload();
  }
</script>

<div class="max-w-3xl">
  <Load from={page}>
    {#snippet children(d)}
      <p class="mb-4 text-soft">Berlaku di semua grup yang menyalakan anti kata kasar. {number(d.words.length)} dari {number(d.max)} kata.</p>
      <form class="mb-6 flex flex-col items-start gap-2" onsubmit={add}>
        <label class="flex w-full flex-col gap-1.5">Tambah kata, satu per baris atau dipisah koma<textarea class="field" bind:value={text} autocapitalize="none" spellcheck="false"></textarea></label>
        <button class="btn btn-main" disabled={!fresh.length}>{fresh.length ? `Tambah ${number(fresh.length)} kata` : 'Tambah'}</button>
      </form>
      {#if d.words.length}
        <input class="field mb-3" type="search" aria-label="Cari kata" placeholder="Cari kata" bind:value={find} />
        <ul class="flex flex-wrap gap-2">
          {#each list as word (word)}<li class="inline-flex max-w-full items-center rounded-md bg-sunken pl-3"><span class="min-w-0 truncate">{word}</span><button class="flex min-h-11 min-w-11 items-center justify-center text-soft hover:text-bad" aria-label="Hapus {word}" onclick={() => drop(word)}><Icon name="close" size={16} /></button></li>{/each}
        </ul>
        {#if !list.length}<p class="text-soft">Tidak ada kata yang cocok.</p>{/if}
      {/if}
    {/snippet}
  </Load>
</div>
