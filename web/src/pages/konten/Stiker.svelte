<script lang="ts">
  import { act, say } from '../../lib/actions.svelte.ts';
  import { get, query, send } from '../../lib/api.ts';
  import { bytes, number, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param, setParam } from '../../lib/router.svelte.ts';
  import type { Sticker, Stickers } from '../../lib/types.ts';
  import Icon from '../../ui/Icon.svelte';
  import Load from '../../ui/Load.svelte';
  import Sheet from '../../ui/Sheet.svelte';

  const kinds: [string, string][] = [['', 'Semua'], ['still', 'Diam'], ['animated', 'Bergerak'], ['sound', 'Bersuara'], ['legacy', 'Koleksi lama'], ['off', 'Dimatikan']];
  const first = resource<Stickers>(() => '/stickers' + query({ kind: param('jenis') }));
  let more = $state.raw<Sticker[]>([]);
  let busy = $state(false);
  let failed = $state('');
  let open = $state<Sticker | null>(null);
  let dialog = $state<HTMLDialogElement>();
  let naming = $state(false);
  let name = $state('');
  let publisher = $state('');

  const shown = $derived([...(first.data?.items ?? []), ...more]);
  const url = (hash: string) => `/api/v1/stickers/${hash}`;
  $effect(() => {
    void first.at;
    more = [];
  });

  async function next() {
    if (busy || !first.data || shown.length >= first.data.total) return;
    busy = true;
    failed = '';
    const started = first.at;
    try {
      const page = Math.floor(shown.length / first.data.pageSize);
      const got = await get<Stickers>('/stickers' + query({ kind: param('jenis'), page }));
      // A filter change meanwhile started a new list.
      if (started === first.at) {
        const have = new Set(shown.map((s) => s.hash));
        more = [...more, ...got.items.filter((s) => !have.has(s.hash))];
      }
    } catch (err) {
      failed = say(err);
    }
    busy = false;
  }
  /** Loads the next page when the end of the grid comes near. */
  function near(node: Element) {
    const seen = new IntersectionObserver((e) => e[0]?.isIntersecting && void next(), { rootMargin: '400px' });
    seen.observe(node);
    return () => seen.disconnect();
  }

  function show(s: Sticker) {
    open = s;
    dialog?.showModal();
  }
  async function turn(s: Sticker, off: boolean) {
    const set = (to: boolean) => (o: { key?: string }) => send('POST', `/stickers/${s.hash}/${to ? 'off' : 'on'}`, undefined, o);
    dialog?.close();
    await act({ label: off ? 'Matikan' : 'Nyalakan', done: off ? 'Stiker dimatikan.' : 'Stiker dipakai lagi.', run: set(off), undo: async (o) => { await set(!off)(o); await first.reload(); } });
    await first.reload();
  }
  async function drop(s: Sticker) {
    dialog?.close();
    await act({ title: 'Hapus stiker ini selamanya?', detail: 'Gambar dan suaranya dihapus dari server dan tidak bisa dikembalikan.', label: 'Hapus selamanya', word: 'HAPUS', done: 'Stiker dihapus.', run: (o) => send('DELETE', `/stickers/${s.hash}`, undefined, o) });
    await first.reload();
  }
</script>

<Load from={first} rows={6}>
  {#snippet children(d)}
    <div class="mb-4 flex flex-wrap items-center gap-x-4 gap-y-2">
      <p class="num min-w-0 grow">{number(d.counts[''] ?? 0)} stiker, {number(d.counts.sound ?? 0)} bersuara, {bytes(d.bytes)}<span class="block text-soft wrap-break-word">Paket: {d.name}, oleh {d.publisher}</span></p>
      <button class="btn" onclick={() => { name = d.name; publisher = d.publisher; naming = true; }}>Ubah nama paket</button>
    </div>
    <div class="mb-4 flex flex-wrap gap-2" role="group" aria-label="Saring stiker">
      {#each kinds as [kind, label] (kind)}
        <button class="min-h-11 rounded-md px-3 {param('jenis') === kind ? 'bg-tint font-semibold text-accent' : 'bg-sunken text-soft hover:text-ink'}" aria-pressed={param('jenis') === kind} onclick={() => setParam('jenis', kind)}>{label} <span class="num font-normal">{number(d.counts[kind] ?? 0)}</span></button>
      {/each}
    </div>
    {#if shown.length}
      <ul class="grid grid-cols-[repeat(auto-fill,minmax(5.25rem,1fr))] gap-1.5 sm:grid-cols-[repeat(auto-fill,minmax(6.5rem,1fr))]">
        {#each shown as s, i (s.hash)}
          <li><button class="relative block aspect-square w-full rounded-md bg-sunken p-1.5 hover:bg-tint" aria-label="Stiker {i + 1}{s.animated ? ', bergerak' : ''}{s.sound ? ', bersuara' : ''}{s.off ? ', dimatikan' : ''}" onclick={() => show(s)}>
            <img src={url(s.hash)} alt="" loading="lazy" decoding="async" width="104" height="104" class="size-full object-contain {s.off ? 'opacity-35 grayscale' : ''}" />
            {#if s.sound}<span class="absolute right-1 bottom-1 rounded-sm bg-raised p-0.5 text-ink"><Icon name="play" size={14} /></span>{/if}
          </button></li>
        {/each}
      </ul>
      {#if shown.length < d.total}
        <div class="mt-4 flex flex-col items-center gap-2" {@attach near}>
          {#if failed}<p class="text-bad" role="alert">{failed}</p>{/if}
          <button class="btn" disabled={busy} onclick={next}>{busy ? 'Memuat…' : 'Muat lagi'}</button>
        </div>
      {/if}
    {:else}
      <p class="py-8 text-soft">{param('jenis') ? 'Tidak ada stiker di saringan ini.' : 'Belum ada stiker. Stiker yang dikirim bot masuk sendiri ke sini.'}</p>
    {/if}
  {/snippet}
</Load>

<dialog bind:this={dialog} class="w-[min(26rem,calc(100vw-2rem))] rounded-lg border border-line bg-raised p-0 text-ink shadow-[0_12px_32px_-8px_rgb(0_0_0/0.35)] backdrop:bg-black/45" aria-label="Rincian stiker" onclose={() => (open = null)}>
  {#snippet detail(s: Sticker)}
    <div class="flex flex-col gap-4 p-5">
      <img src={url(s.hash)} alt="Stiker ukuran penuh" width="512" height="512" class="mx-auto aspect-square w-full max-w-72 rounded-md bg-sunken object-contain p-3" />
      {#if s.sound}<audio class="w-full" controls preload="none" src="/api/v1/sticker-sounds/{s.sound}"></audio>{/if}
      <p class="text-soft">{s.animated ? 'Bergerak' : 'Diam'}{s.sound ? ', bersuara' : ''}, {bytes(s.bytes)}. {s.legacy ? 'Dari koleksi lama.' : `Masuk ${when(s.addedAt)}.`}{s.locked ? ' Sudah dimatikan sejak bot lama.' : s.off ? ' Sedang dimatikan, jadi tidak ikut terkirim.' : ''}</p>
      <div class="flex flex-wrap justify-end gap-2">
        <button class="btn" onclick={() => dialog?.close()}>Tutup</button>
        <a class="btn" href={url(s.hash)} download="stiker-{s.hash.slice(0, 8)}.webp">Unduh</a>
        {#if !s.off}<button class="btn" onclick={() => turn(s, true)}>Matikan</button>
        {:else if !s.locked}<button class="btn" onclick={() => turn(s, false)}>Nyalakan</button><button class="btn btn-bad" onclick={() => drop(s)}>Hapus selamanya</button>{/if}
      </div>
    </div>
  {/snippet}
  {#if open}{@render detail(open)}{/if}
</dialog>

<Sheet title="Nama paket stiker" label="Simpan" done="Nama paket disimpan." bind:open={naming} run={(o) => send('PUT', '/sticker-pack', { name: name.trim(), publisher: publisher.trim() }, o)} onsaved={first.reload}>
  <label class="flex flex-col gap-1.5">Nama paket<input class="field" bind:value={name} maxlength="60" placeholder="Kosong berarti nama bawaan" /></label>
  <label class="flex flex-col gap-1.5">Penerbit<input class="field" bind:value={publisher} maxlength="60" placeholder="Kosong berarti nama bawaan" /></label>
</Sheet>
