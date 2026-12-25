<script lang="ts">
  import { act, inParts, say, toast } from '../../lib/actions.svelte.ts';
  import { get, query, send, type CallOptions } from '../../lib/api.ts';
  import { bytes, number, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param, setParam } from '../../lib/router.svelte.ts';
  import type { Sticker, Stickers } from '../../lib/types.ts';
  import FileButton from '../../ui/FileButton.svelte';
  import Icon from '../../ui/Icon.svelte';
  import Load from '../../ui/Load.svelte';
  import Sheet from '../../ui/Sheet.svelte';
  import Kembar from './Kembar.svelte';

  const kinds: [string, string][] = [['', 'Semua'], ['still', 'Diam'], ['animated', 'Bergerak'], ['sound', 'Bersuara'], ['legacy', 'Koleksi lama'], ['off', 'Dimatikan']];
  const list = (page?: number) => '/stickers' + query({ kind: param('jenis'), page });
  const twins = $derived(param('jenis') === 'kembar');
  const first = resource<Stickers>(() => (twins ? null : list()));
  let more = $state.raw<Sticker[]>([]);
  // What changed since the list was read: a tile changes in place and the page stays where it is.
  let turned = $state.raw<Record<string, boolean>>({});
  let gone = $state.raw<string[]>([]);
  let fresh = $state.raw<Pick<Stickers, 'counts' | 'bytes' | 'total'>>();
  let busy = $state(false);
  let failed = $state('');
  let picking = $state(false);
  let picked = $state<string[]>([]);
  let choices = $state.raw<Record<string, boolean>>({}); // off or not, for stickers that are not on screen yet
  let uploading = $state(false);
  let open = $state<Sticker | null>(null);
  let dialog = $state<HTMLDialogElement>();
  let naming = $state(false);
  let name = $state('');
  let publisher = $state('');

  const shown = $derived([...(first.data?.items ?? []), ...more].filter((s) => !gone.includes(s.hash)).map((s) => (s.hash in turned ? { ...s, off: turned[s.hash]! } : s)));
  const numbers = $derived(fresh ?? first.data);
  const url = (hash: string) => `/api/v1/stickers/${hash}`;
  let listed = 0;
  $effect(() => {
    if (first.at === listed) return;
    listed = first.at;
    more = [];
    turned = {};
    gone = [];
    fresh = undefined;
  });

  async function next() {
    if (busy || !first.data) return;
    busy = true;
    failed = '';
    const started = first.at;
    try {
      // Tiles that no longer belong to this filter are not on the server's pages.
      const left = param('jenis') === 'off' ? shown.filter((s) => !s.off).length : 0;
      const got = await get<Stickers>(list(Math.floor((shown.length - left) / first.data.pageSize)));
      // A filter change meanwhile started a new list.
      if (started === first.at) {
        const have = new Set(shown.map((s) => s.hash));
        more = [...more, ...got.items.filter((s) => !have.has(s.hash))];
        fresh = got;
      }
    } catch (err) {
      failed = say(err);
    }
    busy = false;
  }
  const hasMore = $derived(!!numbers && shown.length - (param('jenis') === 'off' ? shown.filter((s) => !s.off).length : 0) < numbers.total);
  /** Loads the next page when the end of the grid comes near. */
  function near(node: Element) {
    const seen = new IntersectionObserver((e) => e[0]?.isIntersecting && void next(), { rootMargin: '400px' });
    seen.observe(node);
    return () => seen.disconnect();
  }

  const describe = (s: Sticker, i: number) => `Stiker ${i + 1}${s.animated ? ', bergerak' : ''}${s.sound ? ', bersuara' : ''}${s.off ? ', dimatikan' : ''}`;
  function show(s: Sticker) {
    open = s;
    dialog?.showModal();
  }
  /** Reads only the numbers again; an old number is not worth an error. */
  const recount = () => get<Stickers>(list()).then((d) => (fresh = d), () => {});

  async function turn(hashes: string[], off: boolean) {
    const set = (list: string[], to: boolean) => async (o: CallOptions) => {
      await inParts(list, o, async (hashes, one) => {
        const { done } = await send<{ done: string[] }>('POST', `/sticker-bulk/${to ? 'off' : 'on'}`, { hashes }, one);
        turned = { ...turned, ...Object.fromEntries(done.map((h) => [h, to])) };
      });
      void recount();
    };
    dialog?.close();
    const what = hashes.length === 1 ? 'Stiker' : `${number(hashes.length)} stiker`;
    if (await act({ label: off ? 'Matikan' : 'Nyalakan', done: `${what} ${off ? 'dimatikan' : 'dipakai lagi'}.`, run: set(hashes, off), undo: set(hashes, !off) })) picked = [];
  }
  async function drop(hashes: string[]) {
    dialog?.close();
    const ok = await act({
      title: hashes.length === 1 ? 'Hapus stiker ini selamanya?' : `Hapus ${number(hashes.length)} stiker selamanya?`, detail: 'Gambar dan suaranya dihapus dari server dan tidak bisa dikembalikan.', label: 'Hapus selamanya', danger: true,
      done: hashes.length === 1 ? 'Stiker dihapus.' : `${number(hashes.length)} stiker dihapus.`, run: (o) => inParts(hashes, o, async (part, one) => { await send('POST', '/sticker-bulk/delete', { hashes: part }, one); gone = [...gone, ...part]; }),
    });
    if (!ok) return;
    picked = [];
    void recount();
  }
  async function add(form: FormData) {
    uploading = true;
    if (await act({ label: 'Tambah', done: 'Stiker masuk ke koleksi.', run: (o) => send('POST', '/stickers', form, o) })) await first.reload();
    uploading = false;
  }
  function stop() {
    picking = false;
    picked = [];
  }
  async function pickAll() {
    try {
      choices = await get<Record<string, boolean>>('/sticker-choices' + query({ kind: param('jenis') }));
      picked = Object.keys(choices).filter((h) => !gone.includes(h));
    } catch (err) {
      toast(say(err), { bad: true });
    }
  }
  const offNow = $derived({ ...choices, ...Object.fromEntries(shown.map((s) => [s.hash, s.off])), ...turned });
  const chosenOn = $derived(picked.filter((h) => !offNow[h]));
  const chosenOff = $derived(picked.filter((h) => offNow[h]));
</script>

{#snippet filters(counts?: Record<string, number>)}
  <div class="mb-4 flex flex-wrap gap-2" role="group" aria-label="Saring stiker">
    {#each [...kinds, ['kembar', 'Kembar']] as [kind, label] (kind)}
      <button class="min-h-11 rounded-full px-4 {param('jenis') === kind ? 'bg-tint font-semibold text-accent' : 'bg-fill text-soft hover:text-ink'}" aria-pressed={param('jenis') === kind} onclick={() => { picked = []; setParam('jenis', kind!); }}>{label}{#if counts && kind !== 'kembar'}{' '}<span class="num font-normal">{number(counts[kind!] ?? 0)}</span>{/if}</button>
    {/each}
  </div>
{/snippet}

{#if twins}
  {@render filters()}
  <Kembar {url} />
{:else}
  <!-- The filters stay up while a list loads, so another one can be picked. -->
  {#if !first.data}{@render filters()}{/if}
  <Load from={first} rows={6}>
    {#snippet children(d)}
      <div class="mb-4 flex flex-wrap items-center gap-x-2 gap-y-2">
        <p class="num min-w-0 grow">{number(numbers?.counts[''] ?? 0)} stiker, {number(numbers?.counts.sound ?? 0)} bersuara, {bytes(numbers?.bytes ?? 0)}<span class="block text-soft wrap-break-word">Paket: {d.name}, oleh {d.publisher}</span></p>
        <button class="btn" onclick={() => { name = d.name; publisher = d.publisher; naming = true; }}>Ubah nama paket</button>
        <FileButton label={uploading ? 'Membuat stiker…' : 'Tambah stiker'} accept="image/png,image/jpeg,image/webp,image/gif,video/mp4" disabled={uploading} onfile={add} />
        <button class="btn {picking ? '' : 'btn-main'}" onclick={() => (picking ? stop() : (picking = true))}>{picking ? 'Selesai memilih' : 'Pilih stiker'}</button>
      </div>
      {@render filters(numbers?.counts)}
      {#if picking}
        <div class="sticky top-0 z-5 mb-3 flex flex-wrap items-center gap-2 bg-paper py-2">
          <p class="num grow" role="status">{number(picked.length)} dipilih</p>
          {#if picked.length}<button class="btn btn-quiet" onclick={() => (picked = [])}>Kosongkan</button>{/if}
          <button class="btn btn-quiet" onclick={pickAll}>Pilih semua</button>
          {#if chosenOff.length}<button class="btn" onclick={() => turn(chosenOff, false)}>Nyalakan</button>{/if}
          <button class="btn" disabled={!chosenOn.length} onclick={() => turn(chosenOn, true)}>Matikan</button>
          <button class="btn btn-bad" disabled={!picked.length} onclick={() => drop(picked)}>Hapus</button>
        </div>
      {/if}
      {#if shown.length}
        <ul class="grid grid-cols-[repeat(auto-fill,minmax(5.25rem,1fr))] gap-1.5 sm:grid-cols-[repeat(auto-fill,minmax(6.5rem,1fr))]">
          {#each shown as s, i (s.hash)}
            {#snippet tile()}
              <img src="{url(s.hash)}/small" alt="" loading="lazy" decoding="async" width="104" height="104" class="size-full object-contain {s.off ? 'opacity-35 grayscale' : ''}" />
              {#if s.sound}<span class="absolute right-1 bottom-1 rounded-sm bg-raised p-0.5 text-ink"><Icon name="play" size={14} /></span>{/if}
              {#if s.animated}<span class="absolute bottom-1 left-1 rounded-sm bg-raised px-1 text-[0.6875rem] leading-4 font-semibold text-ink">GIF</span>{/if}
            {/snippet}
            <li>{#if picking}<label class="relative block aspect-square w-full rounded-md bg-raised p-1.5 has-checked:bg-tint has-checked:outline-2 has-checked:outline-accent has-focus-visible:outline-2 {s.locked ? 'cursor-not-allowed' : 'cursor-pointer hover:bg-tint'}"><input type="checkbox" class="absolute top-1.5 left-1.5 size-5" aria-label={describe(s, i)} value={s.hash} disabled={s.locked} bind:group={picked} />{@render tile()}</label>
              {:else}<button class="relative block aspect-square w-full rounded-md bg-raised p-1.5 hover:bg-tint" aria-label={describe(s, i)} onclick={() => show(s)} oncontextmenu={(e) => { if (s.locked) return; e.preventDefault(); picking = true; picked = [s.hash]; }}>{@render tile()}</button>{/if}</li>
          {/each}
        </ul>
        {#if hasMore}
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
{/if}

<dialog bind:this={dialog} class="w-[min(26rem,calc(100vw-2rem))] sheet" aria-label="Rincian stiker" onclose={() => (open = null)}>
  {#snippet detail(s: Sticker)}
    <div class="flex flex-col gap-4 p-5">
      <img src={url(s.hash)} alt="Stiker ukuran penuh" width="512" height="512" class="mx-auto aspect-square w-full max-w-72 rounded-md bg-sunken object-contain p-3" />
      {#if s.sound}<audio class="w-full" controls preload="none" src="/api/v1/sticker-sounds/{s.sound}"></audio>{/if}
      <p class="text-soft">{s.animated ? 'Bergerak' : 'Diam'}{s.sound ? ', bersuara' : ''}, {bytes(s.bytes)}. {s.legacy ? 'Dari koleksi lama.' : `Masuk ${when(s.addedAt)}.`}{s.locked ? ' Sudah dimatikan sejak bot lama.' : s.off ? ' Sedang dimatikan, jadi tidak ikut terkirim.' : ''}</p>
      <div class="flex flex-wrap justify-end gap-2">
        <button class="btn" onclick={() => dialog?.close()}>Tutup</button>
        <a class="btn" href={url(s.hash)} download="stiker-{s.hash.slice(0, 8)}.webp">Unduh</a>
        {#if !s.off}<button class="btn" onclick={() => turn([s.hash], true)}>Matikan</button>
        {:else if !s.locked}<button class="btn" onclick={() => turn([s.hash], false)}>Nyalakan</button>{/if}
        {#if !s.locked}<button class="btn btn-bad" onclick={() => drop([s.hash])}>Hapus</button>{/if}
      </div>
    </div>
  {/snippet}
  {#if open}{@render detail(open)}{/if}
</dialog>

<Sheet title="Nama paket stiker" label="Simpan" done="Nama paket disimpan." bind:open={naming} run={(o) => send('PUT', '/sticker-pack', { name: name.trim(), publisher: publisher.trim() }, o)} onsaved={first.reload}>
  <label class="flex flex-col gap-1.5">Nama paket<input class="field" bind:value={name} maxlength="60" placeholder="Kosong berarti nama bawaan" /></label>
  <label class="flex flex-col gap-1.5">Penerbit<input class="field" bind:value={publisher} maxlength="60" placeholder="Kosong berarti nama bawaan" /></label>
</Sheet>
