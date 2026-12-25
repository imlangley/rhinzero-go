<script lang="ts">
  import { act, say, toast } from '../../lib/actions.svelte.ts';
  import { get, send } from '../../lib/api.ts';
  import { byName, bytes, number, span, when } from '../../lib/format.ts';
  import { on } from '../../lib/live.svelte.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param, setParam } from '../../lib/router.svelte.ts';
  import type { BroadcastPlan, BroadcastRun, Broadcasts, Group, TargetList } from '../../lib/types.ts';
  import FileButton from '../../ui/FileButton.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Sheet from '../../ui/Sheet.svelte';
  import Tabs from '../../ui/Tabs.svelte';
  import Riwayat from './Riwayat.svelte';
  import Simpanan from './Simpanan.svelte';

  const pace = 1850; // the usual pause between two groups, in ms
  const page = resource<Broadcasts>(() => '/broadcasts', 30_000);
  const plans = resource<BroadcastPlan[]>(() => '/broadcast-plans', 30_000);
  const lists = resource<TargetList[]>(() => '/target-lists');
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
  let plan = $state(''); // the saved broadcast being changed
  let name = $state('');
  let later = $state(false);
  let at = $state(''); // as typed, in WIB
  let listOpen = $state(false);
  let listName = $state('');

  const left = $derived((page.data?.limit ?? 0) - (page.data?.used ?? 0));
  const shown = $derived((groups.data ?? []).filter((g) => g.name.toLowerCase().includes(find.trim().toLowerCase()) && (!show || (show === 'admin' ? g.botAdmin : show === 'ramai' ? g.messages > 0 : g.ai))).toSorted(byName));
  const chosen = $derived((groups.data ?? []).filter((g) => picked.includes(g.id)));
  const waiting = $derived((plans.data ?? []).filter((p) => p.status === 'draft' || p.status === 'scheduled').length);
  const allShown = $derived(shown.length > 0 && shown.every((g) => picked.includes(g.id)));
  const ready = $derived(!!text.trim() || !!file);
  const sendAt = $derived(later && at ? Date.parse(`${at}:00+07:00`) : 0);
  const planName = $derived(name.trim() || text.trim().split('\n')[0]!.slice(0, 40).trim() || 'Siaran');
  const body = $derived({ status, text, media: file?.id ?? '', targets: picked, plan, name: planName });
  const problem = $derived(!ready ? 'Isi pesan atau media dulu.' : !picked.length ? 'Pilih grup tujuannya dulu.' : later ? (!sendAt ? 'Pilih waktu kirimnya dulu.' : page.data && picked.length > page.data.limit ? `Satu siaran paling banyak ${number(page.data.limit)} grup.` : '') : picked.length > left ? `Sisa kuota jam ini ${number(left)} grup. Kurangi ${number(picked.length - left)} grup.` : page.data?.running.length ? 'Siaran lain masih berjalan.' : '');
  $effect(() => on('broadcast', () => { void page.reload(); void plans.reload(); }));

  function clear() {
    detach();
    [text, name, plan, at, picked, later] = ['', '', '', '', [], false];
  }
  /** Fills the form from a saved broadcast. As a copy, the saved one stays as it is. */
  function load(p: BroadcastPlan, copy = false, targets = p.targets.map((t) => t.id)) {
    clear();
    const known = groups.data && new Set(groups.data.map((g) => g.id));
    picked = known ? targets.filter((id) => known.has(id)) : targets;
    if (picked.length < targets.length) toast(`${number(targets.length - picked.length)} grup dilewati karena bot sudah tidak di sana.`);
    [status, text, name, plan] = [p.groupStatus, p.text, p.name, copy ? '' : p.id];
    if (p.mime) file = { id: p.id, mime: p.mime, bytes: 0, name: 'Media tersimpan', url: `/api/v1/broadcast-plans/${p.id}/media` };
    if (p.sendAt && !copy) {
      later = true;
      at = new Date(p.sendAt + 7 * 3_600_000).toISOString().slice(0, 16);
    }
    setParam('bagian', '');
    scrollTo({ top: 0 });
  }
  /** Prepares the same broadcast for the groups that surely did not get it. */
  async function again(p: BroadcastPlan) {
    try {
      const run = await get<BroadcastRun>(`/broadcasts/${p.runId}`);
      load(p, true, (run.targets ?? []).filter((t) => t.status === 'failed').map((t) => t.id));
    } catch (err) {
      toast(say(err), { bad: true });
    }
  }
  async function store() {
    if (await act({ label: 'Simpan', done: 'Draf disimpan.', run: (o) => send('POST', '/broadcast-plans', body, o) })) await saved();
  }
  async function saved() {
    clear();
    await plans.reload();
    setParam('bagian', 'simpanan');
  }
  async function schedule() {
    const big = picked.length > 50;
    const ok = await act({
      title: `Jadwalkan ke ${number(picked.length)} grup?`, detail: `Dikirim ${when(sendAt)} WIB sebagai ${status ? 'status grup' : 'pesan di grup'}. Kalau bot mati lebih dari 30 menit saat itu, siarannya dibatalkan.`,
      label: 'Jadwalkan', word: big ? 'KIRIM' : undefined, done: 'Siaran dijadwalkan.', run: (o) => send('POST', big ? '/broadcast-plans/large' : '/broadcast-plans', { ...body, sendAt }, o),
    });
    if (ok) await saved();
  }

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
    if (file?.url.startsWith('blob:')) URL.revokeObjectURL(file.url);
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
      clear();
      await Promise.all([page.reload(), plans.reload()]);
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
  <Tabs label="Bagian siaran" tabs={[['', 'Tulis'], ['simpanan', `Draf dan jadwal${waiting ? ` ${waiting}` : ''}`], ['riwayat', 'Riwayat']]} />
  {#if param('bagian') === 'simpanan'}
    <Simpanan {plans} {lists} onopen={load} />
  {:else if param('bagian') === 'riwayat'}
    <Riwayat from={page} plans={plans.data} onagain={again} />
  {:else}
  {#if plan}<p class="note mb-6 flex flex-wrap items-center gap-x-3"><span class="grow text-ink">Mengubah "{name}".</span><button class="btn btn-quiet" onclick={clear}>Tulis yang baru</button></p>{/if}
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
          {#if file}<button class="btn" onclick={detach}>Lepas</button><span class="min-w-0 truncate text-soft">{file.name}{file.bytes ? `, ${bytes(file.bytes)}` : ''}</span>{:else}<span class="text-soft">JPG, PNG, atau MP4 sampai 16 MB</span>{/if}
        </div>
      </section>

      <section aria-labelledby="tujuan">
        <h2 id="tujuan" class="mb-3">2. Tujuan <span class="num font-normal text-soft">{number(picked.length)} dipilih</span></h2>
        <div class="mb-3 flex flex-wrap gap-2">
          {#each lists.data ?? [] as l (l.id)}<button class="btn" onclick={() => (picked = l.targets.map((t) => t.id).filter((id) => groups.data?.some((g) => g.id === id)))}>{l.name} <span class="num font-normal text-soft">{number(l.targets.length)}</span></button>{/each}
          <button class="btn btn-quiet" disabled={!picked.length} onclick={() => { listName = ''; listOpen = true; }}>Simpan pilihan ini</button>
        </div>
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
        <div class="mb-3 flex flex-wrap gap-x-6" role="radiogroup" aria-label="Waktu kirim">
          <label class="flex min-h-11 items-center gap-2.5"><input type="radio" class="size-5" checked={!later} onchange={() => (later = false)} />Sekarang</label>
          <label class="flex min-h-11 items-center gap-2.5"><input type="radio" class="size-5" checked={later} onchange={() => (later = true)} />Nanti</label>
        </div>
        <div class="mb-3 grid max-w-xl gap-3 sm:grid-cols-2">
          {#if later}<label class="flex flex-col gap-1.5">Waktu, WIB<input class="field num" type="datetime-local" bind:value={at} /></label>{/if}
          <label class="flex flex-col gap-1.5">Nama, hanya kamu yang lihat<input class="field" bind:value={name} maxlength="60" placeholder={planName} /></label>
        </div>
        <div class="flex flex-wrap gap-2">
          <button class="btn btn-main" disabled={!!problem || sending} onclick={later ? schedule : start}>{later ? 'Jadwalkan' : 'Kirim'}{picked.length ? ` ke ${number(picked.length)} grup` : ''}</button>
          <button class="btn" disabled={!ready} onclick={store}>Simpan sebagai draf</button>
        </div>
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
  {/if}

  <Sheet title="Simpan {number(picked.length)} grup sebagai daftar" label="Simpan" done="Daftar grup disimpan." bind:open={listOpen} ready={!!listName.trim()} run={(o) => send('POST', '/target-lists', { name: listName, targets: picked }, o)} onsaved={lists.reload}>
    <label class="flex flex-col gap-1.5">Nama daftar<input class="field" bind:value={listName} maxlength="60" placeholder="Misalnya: grup jualan" /></label>
    <p class="text-soft">Nama yang sudah ada akan diganti isinya.</p>
  </Sheet>
</Page>
