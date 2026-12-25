<script lang="ts">
  import { act, say } from '../../lib/actions.svelte.ts';
  import { get, send } from '../../lib/api.ts';
  import { bytes, number, when } from '../../lib/format.ts';
  import { on } from '../../lib/live.svelte.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { Storage, StoredItem } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  type Area = Storage['areas'][number];
  const page = resource<Storage>(() => '/storage');
  const backups = resource<{ items: StoredItem[]; max: number }>(() => '/backups');
  let area = $state<Area | null>(null);
  let items = $state.raw<StoredItem[] | null>(null);
  let picked = $state<string[]>([]);
  let error = $state('');
  let making = $state(false);

  const chosen = $derived(items?.filter((i) => picked.includes(i.name)) ?? []);
  const size = $derived(chosen.reduce((sum, i) => sum + i.bytes, 0));
  $effect(() => on('storage', () => void page.reload()));

  async function look(a: Area) {
    if (area?.id === a.id) { area = null; return; }
    area = a;
    items = null;
    error = '';
    try {
      const list = await get<StoredItem[]>(`/storage/${a.id}`);
      if (area?.id !== a.id) return;
      items = list;
      picked = list.map((i) => i.name);
    } catch (err) {
      error = say(err);
    }
  }
  async function clean(a: Area) {
    const list = chosen;
    if (await act({ title: `Hapus ${number(list.length)} item, ${bytes(size)}?`, detail: `Dari ${a.label.toLowerCase()}. Hanya yang kamu centang yang dihapus, dan tidak bisa dikembalikan.`, label: 'Hapus', word: a.word || undefined, danger: true, done: `${bytes(size)} dibersihkan.`, run: (o) => send('POST', `/storage/${a.id}/clean`, { items: list }, o) })) area = null;
    await page.reload();
  }
  async function backup() {
    making = true;
    await act({ label: 'Buat cadangan', done: 'Cadangan database dibuat.', run: (o) => send('POST', '/backups', undefined, o) });
    making = false;
    await backups.reload();
  }
  async function download(b: StoredItem) {
    let link = '';
    if (await act({ title: 'Unduh cadangan database?', detail: 'Isinya obrolan AI, ingatan, dan nomor semua user. Simpan di tempat yang aman.', label: 'Unduh', word: 'UNDUH', done: 'Unduhan dimulai.', run: async (o) => { link = await send<string>('POST', `/backups/${b.name}/open`, undefined, o); } })) location.href = link;
  }
  async function drop(b: StoredItem) {
    await act({ title: `Hapus cadangan ${when(b.at)}?`, detail: b.name, label: 'Hapus', word: 'HAPUS', done: 'Cadangan dihapus.', run: (o) => send('DELETE', `/backups/${b.name}`, undefined, o) });
    await backups.reload();
  }
</script>

<Page title="Penyimpanan" back="/sistem">
  <Load from={page} rows={8}>
    {#snippet children(d)}
      {#if d.total}
        <p class="num text-lg font-semibold">Sisa {bytes(d.free)} dari {bytes(d.total)}</p>
        <div class="mt-2 mb-6 h-2 overflow-hidden rounded-full bg-sunken" role="img" aria-label="Disk terpakai {Math.round((1 - d.free / d.total) * 100)} persen"><div class="h-full origin-left {d.free / d.total < 0.1 ? 'bg-bad' : 'bg-accent'}" style:transform="scaleX({1 - d.free / d.total})"></div></div>
      {/if}
      <h2 class="mb-2">Isi folder bot</h2>
      {#if !d.at}<p class="note" role="status">Sedang menghitung ukuran folder. Hasilnya muncul sendiri.</p>{/if}
      <ul class="rows num">
        {#each d.areas as a (a.id)}
          <li>
            <div class="row flex-wrap"><span class="min-w-0 grow basis-48"><span class="block wrap-break-word">{a.label}</span><span class="block text-soft">{a.closed ? 'Bot tidak punya izin membuka folder ini. Atur lewat SSH.' : a.hint}</span></span>
              <span class="text-right">{a.closed ? '' : bytes(a.bytes)}<span class="block text-soft">{a.closed ? '' : `${number(a.files)} file`}</span></span>
              {#if a.cleanable}<button class="btn" aria-expanded={area?.id === a.id} onclick={() => look(a)}>{area?.id === a.id ? 'Tutup' : 'Bersihkan'}</button>{/if}</div>
            {#if area?.id === a.id}
              <div class="mb-3 rounded-md bg-sunken p-3">
                {#if error}<p class="text-bad" role="alert">{error}</p>
                {:else if !items}<p class="text-soft" role="status">Membuka daftar…</p>
                {:else if !items.length}<p class="text-soft">Tidak ada yang bisa dibersihkan sekarang.</p>
                {:else}
                  <ul class="max-h-80 overflow-y-auto">
                    {#each items as i (i.name)}<li><label class="flex min-h-11 items-center gap-3"><input type="checkbox" class="size-5 shrink-0" value={i.name} bind:group={picked} /><span class="min-w-0 grow truncate" title={i.name}>{i.name}</span><span class="shrink-0 text-soft max-sm:hidden">{when(i.at)}</span><span class="w-16 shrink-0 text-right">{bytes(i.bytes)}</span></label></li>{/each}
                  </ul>
                  <button class="btn btn-bad mt-3" disabled={!chosen.length} onclick={() => clean(a)}>Hapus {number(chosen.length)} item, {bytes(size)}</button>
                {/if}
              </div>
            {/if}
          </li>
        {/each}
      </ul>
      {#if d.at}<p class="mt-2 text-soft">Dihitung {when(d.at)}, diperbarui tiap 10 menit.</p>{/if}
    {/snippet}
  </Load>

  <section class="mt-10" aria-labelledby="cadangan">
    <div class="mb-2 flex flex-wrap items-center gap-3"><h2 id="cadangan" class="grow">Cadangan database</h2><button class="btn" disabled={making || (backups.data?.items.length ?? 0) >= (backups.data?.max ?? 1)} onclick={backup}>{making ? 'Membuat…' : 'Buat cadangan'}</button></div>
    <p class="mb-3 text-soft">Salinan data bot: user, kredit, grup, dan ingatan. Sesi WhatsApp tidak ikut. Paling banyak {backups.data?.max ?? 5}. Memulihkannya lewat SSH.</p>
    <Load from={backups} rows={2}>
      {#snippet children(d)}
        {#if d.items.length}
          <ul class="rows num">{#each d.items as b (b.name)}<li class="row flex-wrap"><span class="min-w-0 grow">{when(b.at)}<span class="block text-soft">{bytes(b.bytes)}</span></span><button class="btn" onclick={() => download(b)}>Unduh</button><button class="btn btn-bad" onclick={() => drop(b)}>Hapus</button></li>{/each}</ul>
        {:else}<p class="text-soft">Belum ada cadangan.</p>{/if}
      {/snippet}
    </Load>
  </section>
</Page>
