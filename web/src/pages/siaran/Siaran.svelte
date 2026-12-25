<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { byName, bytes, number, span } from '../../lib/format.ts';
  import { on } from '../../lib/live.svelte.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { Broadcasts, Group } from '../../lib/types.ts';
  import FileButton from '../../ui/FileButton.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Riwayat from './Riwayat.svelte';

  const pace = 1850; // the usual pause between two groups, in ms
  const page = resource<Broadcasts>(() => '/broadcasts');
  const groups = resource<Group[]>(() => '/groups');
  let status = $state(false);
  let text = $state('');
  let file = $state<{ id: string; mime: string; bytes: number; name: string; url: string } | null>(null);
  let uploading = $state(false);
  let find = $state('');
  let show = $state('');
  let picked = $state<string[]>([]);
  let testing = $state(false);
  let sending = $state(false);

  const left = $derived((page.data?.limit ?? 0) - (page.data?.used ?? 0));
  const shown = $derived((groups.data ?? []).filter((g) => g.name.toLowerCase().includes(find.trim().toLowerCase()) && (!show || (show === 'admin' ? g.botAdmin : show === 'ramai' ? g.messages > 0 : g.ai))).toSorted(byName));
  const chosen = $derived((groups.data ?? []).filter((g) => picked.includes(g.id)));
  const allShown = $derived(shown.length > 0 && shown.every((g) => picked.includes(g.id)));
  const ready = $derived(!!text.trim() || !!file);
  const body = $derived({ status, text, media: file?.id ?? '', targets: picked });
  const problem = $derived(!ready ? 'Isi pesan atau media dulu.' : !picked.length ? 'Pilih grup tujuannya dulu.' : picked.length > left ? `Sisa kuota jam ini ${number(left)} grup. Kurangi ${number(picked.length - left)} grup.` : page.data?.running.length ? 'Siaran lain masih berjalan.' : '');
  $effect(() => on('broadcast', () => void page.reload()));

  async function attach(form: FormData, name: string) {
    uploading = true;
    let got: { id: string; mime: string; bytes: number } | undefined;
    const url = URL.createObjectURL(form.get('file') as File);
    if (await act({ label: 'Pasang', done: 'Media terpasang.', run: async (o) => { got = await send('POST', '/broadcast-media', form, o); } }) && got) {
      detach();
      file = { ...got, name, url };
    } else URL.revokeObjectURL(url);
    uploading = false;
  }
  function detach() {
    if (file) URL.revokeObjectURL(file.url);
    file = null;
  }
  async function test() {
    testing = true;
    await act({ label: 'Kirim contoh', done: 'Contoh dikirim ke nomor owner.', run: (o) => send('POST', '/broadcasts/preview', { ...body, targets: [] }, o) });
    testing = false;
  }
  async function start() {
    const big = picked.length > 50;
    sending = true;
    const ok = await act({
      title: `Kirim ke ${number(picked.length)} grup?`, detail: `${status ? 'Muncul sebagai status grup' : 'Masuk sebagai pesan di grup'}. Pesan yang sudah terkirim tidak ditarik lagi oleh panel.`,
      label: 'Kirim sekarang', word: big ? 'KIRIM' : undefined, done: 'Siaran mulai dikirim.', run: (o) => send('POST', big ? '/broadcasts/large' : '/broadcasts', body, o),
    });
    sending = false;
    if (ok) {
      detach();
      text = '';
      picked = [];
      await page.reload();
      scrollTo({ top: 0 });
    }
  }
  const toggleShown = () => {
    const ids = shown.map((g) => g.id);
    picked = allShown ? picked.filter((id) => !ids.includes(id)) : [...new Set([...picked, ...ids])];
  };
</script>

<Page title="Siaran" wide lead="Satu pesan ke banyak grup. Kuotanya dihitung bersama dengan .bc di WhatsApp.">
  <Riwayat from={page} live />
  <div class="grid gap-x-10 gap-y-8 lg:grid-cols-[minmax(0,1fr)_20rem]">
    <div class="flex min-w-0 flex-col gap-8">
      <section aria-labelledby="isi-pesan">
        <h2 id="isi-pesan" class="mb-3">1. Isi</h2>
        <div class="mb-3 flex flex-wrap gap-x-6" role="radiogroup" aria-label="Bentuk siaran">
          <label class="flex min-h-11 items-center gap-2.5"><input type="radio" class="size-5" checked={!status} onchange={() => (status = false)} />Pesan di grup</label>
          <label class="flex min-h-11 items-center gap-2.5"><input type="radio" class="size-5" checked={status} onchange={() => (status = true)} />Status grup</label>
        </div>
        <label class="flex flex-col gap-1.5">{file ? 'Keterangan' : 'Teks'}<textarea class="field min-h-36" bind:value={text} maxlength={file ? 1024 : 4096}></textarea></label>
        <div class="mt-3 flex flex-wrap items-center gap-2">
          <FileButton label={uploading ? 'Mengirim…' : file ? 'Ganti media' : 'Pasang gambar atau video'} accept="image/png,image/jpeg,video/mp4" disabled={uploading} onfile={attach} />
          {#if file}<button class="btn" onclick={detach}>Lepas</button><span class="min-w-0 truncate text-soft">{file.name}, {bytes(file.bytes)}</span>{:else}<span class="text-soft">JPG, PNG, atau MP4 sampai 16 MB</span>{/if}
        </div>
      </section>

      <section aria-labelledby="tujuan">
        <h2 id="tujuan" class="mb-3">2. Tujuan <span class="num font-normal text-soft">{number(picked.length)} dipilih</span></h2>
        <div class="mb-2 flex gap-2"><input class="field" type="search" aria-label="Cari grup" placeholder="Cari grup" bind:value={find} />
          <select class="field w-auto" aria-label="Saring grup" bind:value={show}><option value="">Semua</option><option value="admin">Bot admin</option><option value="ramai">Aktif 7 hari</option><option value="ai">AI nyala</option></select></div>
        <Load from={groups} rows={6}>
          {#snippet children()}
            <label class="flex min-h-11 items-center gap-3 border-b border-line font-medium"><input type="checkbox" class="size-5" checked={allShown} disabled={!shown.length} onchange={toggleShown} />Semua yang tampil ({number(shown.length)})</label>
            <ul class="max-h-80 overflow-y-auto border-b border-line">
              {#each shown as g (g.id)}<li><label class="flex min-h-11 items-center gap-3"><input type="checkbox" class="size-5 shrink-0" value={g.id} bind:group={picked} /><span class="min-w-0 grow truncate">{g.name || 'Tanpa nama'}</span><span class="num shrink-0 pr-2 text-soft">{number(g.members)}</span></label></li>{/each}
            </ul>
            {#if !shown.length}<p class="py-3 text-soft">Tidak ada grup yang cocok.</p>{/if}
          {/snippet}
        </Load>
      </section>

      <section aria-labelledby="periksa">
        <h2 id="periksa" class="mb-3">3. Periksa</h2>
        <dl class="rows num">
          <div class="flex flex-wrap justify-between gap-x-6 py-2.5"><dt class="text-soft">Dikirim ke</dt><dd class="min-w-0 wrap-anywhere">{chosen.length ? chosen.slice(0, 6).map((g) => g.name || 'Tanpa nama').join(', ') + (chosen.length > 6 ? ` dan ${number(chosen.length - 6)} lagi` : '') : 'belum ada'}</dd></div>
          <div class="flex justify-between gap-x-6 py-2.5"><dt class="text-soft">Perkiraan lama</dt><dd>{picked.length ? span(picked.length * pace) : 'belum ada'}</dd></div>
          <div class="flex justify-between gap-x-6 py-2.5"><dt class="text-soft">Sisa kuota jam ini</dt><dd class={picked.length > left ? 'font-semibold text-bad' : ''}>{page.data ? `${number(left)} dari ${number(page.data.limit)} grup` : 'memeriksa…'}</dd></div>
        </dl>
        <button class="btn mt-3" disabled={!ready || testing} onclick={test}>{testing ? 'Mengirim contoh…' : 'Kirim ke diri sendiri dulu'}</button>
        {#if status}<p class="mt-2 text-soft">Contoh datang sebagai pesan biasa, bukan status.</p>{/if}
      </section>

      <section aria-labelledby="kirim">
        <h2 id="kirim" class="mb-3">4. Kirim</h2>
        <button class="btn btn-main" disabled={!!problem || sending} onclick={start}>{picked.length ? `Kirim ke ${number(picked.length)} grup` : 'Kirim'}</button>
        {#if problem}<p class="mt-2 text-soft" role="status">{problem}</p>{/if}
      </section>
    </div>

    <aside class="max-lg:order-first lg:sticky lg:top-8 lg:self-start" aria-label="Pratinjau">
      <div class="rounded-lg bg-sunken p-4">
        <div class="max-w-72 rounded-lg rounded-tl-none bg-raised p-2 shadow-[0_1px_1px_rgb(0_0_0/0.12)]">
          {#if file}{#if file.mime.startsWith('video')}<video src={file.url} controls muted class="mb-1.5 max-h-60 w-full rounded-md"></video>{:else}<img src={file.url} alt="Media siaran" class="mb-1.5 max-h-60 w-full rounded-md object-cover" />{/if}{/if}
          <p class="px-1 whitespace-pre-wrap wrap-anywhere {text ? '' : 'text-soft'}">{text || (file ? '' : 'Isi pesan tampil di sini.')}</p>
          <p class="mx-1 mt-2 border-l-2 border-edge pl-2 text-soft"><b>Pengumuman dari</b> Owner</p>
        </div>
      </div>
    </aside>
  </div>
  <Riwayat from={page} />
</Page>
