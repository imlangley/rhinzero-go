<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { go, param } from '../../lib/router.svelte.ts';
  import type { GroupInfo } from '../../lib/types.ts';
  import Bars from '../../ui/Bars.svelte';
  import Chart from '../../ui/Chart.svelte';
  import LabelSheet from '../../ui/LabelSheet.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Sheet from '../../ui/Sheet.svelte';
  import Tabs from '../../ui/Tabs.svelte';
  import WordList from '../../ui/WordList.svelte';
  import Anggota from './Anggota.svelte';
  import Jadwal from './Jadwal.svelte';

  let { id }: { id: string } = $props();
  const group = resource<GroupInfo>(() => `/groups/${id}`);
  const path = $derived(`/groups/${id}`);
  let labelOpen = $state(false);
  let editOpen = $state(false);
  let what = $state<'name' | 'description'>('name');
  let text = $state('');
  let invite = $state('');
  let noticeOpen = $state(false);
  let leaveNotice = $state(false);
  let noticeType = $state('text');
  const types: [string, string][] = [['text', 'Teks saja'], ['image', 'Teks dengan foto'], ['linkpreview', 'Kartu tautan kanal'], ['order', 'Kartu pesanan'], ['product', 'Kartu produk']];
  const list = (name: string) => (value: string, add: boolean) => (o: object) => send('PATCH', `${path}/list`, { list: name, value, add }, o);

  const setFeature = (key: string, value: string) => (o: object) => send('PATCH', path, { key, value }, o);
  async function toggle(key: string, name: string, box: HTMLInputElement) {
    const on = box.checked;
    const ok = await act({ label: 'Simpan', done: `${name} ${on ? 'nyala' : 'mati'}.`, run: setFeature(key, on ? 'on' : 'off'), undo: async (o) => { await setFeature(key, on ? 'off' : 'on')(o); await group.reload(); } });
    if (!ok) box.checked = !on;
    await group.reload();
  }
  async function antilink(g: GroupInfo, select: HTMLSelectElement) {
    const before = g.antilink;
    if (!(await act({ label: 'Simpan', done: 'Antitautan disimpan.', run: setFeature('antilink', select.value), undo: async (o) => { await setFeature('antilink', before)(o); await group.reload(); } }))) select.value = before;
    await group.reload();
  }
  async function setOpen(g: GroupInfo) {
    await act(g.closed
      ? { title: `Buka ${g.name}?`, detail: 'Semua anggota bisa mengirim pesan lagi.', label: 'Buka grup', done: 'Grup dibuka.', run: (o) => send('PATCH', `${path}/info`, { what: 'open' }, o) }
      : { title: `Tutup ${g.name}?`, detail: 'Hanya admin yang bisa mengirim pesan.', label: 'Tutup grup', done: 'Grup ditutup.', run: (o) => send('PATCH', `${path}/info`, { what: 'close' }, o) });
    await group.reload();
  }
  const showInvite = () => act({ label: 'Lihat', done: 'Tautan ditampilkan.', run: async (o) => { invite = await send<string>('POST', `${path}/invite`, { reset: false }, o); } });
  const resetInvite = (g: GroupInfo) => act({ title: `Buat tautan undangan baru untuk ${g.name}?`, detail: 'Tautan yang lama langsung tidak bisa dipakai.', label: 'Buat baru', danger: true, done: 'Tautan baru dibuat.', run: async (o) => { invite = await send<string>('POST', `${path}/invite`, { reset: true }, o); } });
  async function photo(input: HTMLInputElement, g: GroupInfo) {
    const file = input.files?.[0];
    input.value = '';
    if (!file) return;
    const form = new FormData();
    form.set('file', file);
    await act({ title: `Ganti foto ${g.name}?`, detail: `Semua anggota melihat foto baru: ${file.name}.`, label: 'Ganti foto', done: 'Foto grup diganti.', run: (o) => send('POST', `${path}/photo`, form, o) });
  }
  async function leave(g: GroupInfo) {
    if (await act({ title: `Bot keluar dari ${g.name}?`, detail: 'Setelan, statistik, dan ingatan AI grup ini ikut terhapus. Bot hanya bisa masuk lagi lewat undangan.', label: 'Keluar dari grup', word: 'KELUAR', done: 'Bot keluar dari grup.', run: (o) => send('POST', `${path}/leave`, undefined, o) })) go('/grup');
  }
  async function forget(g: GroupInfo) {
    await act({ title: `Hapus data ${g.name}?`, detail: 'Fitur, statistik anggota, ingatan AI, dan label bot kembali kosong. Jadwal dan peringatan anggota tetap ada, dan bot tetap di grup.', label: 'Hapus data', word: 'HAPUS', done: 'Data grup dihapus.', run: (o) => send('DELETE', path, undefined, o) });
    await group.reload();
  }
  function editNotice(g: GroupInfo, leaving: boolean) {
    leaveNotice = leaving;
    const now = leaving ? g.leave : g.welcome;
    noticeType = now.type || 'linkpreview';
    text = now.text;
    noticeOpen = true;
  }
</script>

{#snippet switches(g: GroupInfo, moderation: boolean)}
  <ul class="rows gap-x-12 xl:grid xl:grid-cols-2 xl:divide-y-0 xl:border-b-0 xl:*:border-b xl:*:border-line">
    {#each g.features.filter((f) => f.moderation === moderation) as f (f.key)}
      <li class="row"><label class="min-w-0 grow" for="f-{f.key}"><span class="block">{f.label}</span><span class="block text-soft">{f.hint}</span></label>
        <input id="f-{f.key}" class="switch" type="checkbox" role="switch" checked={f.on} onchange={(e) => toggle(f.key, f.label, e.currentTarget)} /></li>
    {/each}
  </ul>
{/snippet}

<Load from={group} rows={8}>
  {#snippet children(g)}
    <Page title={g.name || 'Tanpa nama'} back="/grup" wide>
      <p class="num -mt-3 mb-5 text-soft">{number(g.members)} anggota, {number(g.admins)} admin{#if g.closed}, sedang ditutup{/if}. Bot {g.botAdmin ? 'jadi admin' : 'bukan admin'}.</p>
      {#if !g.live}<p class="note mb-4">WhatsApp tidak menjawab, jadi data anggota dan admin tidak tampil. Setelan di bawah tetap bisa diubah.</p>{/if}
      <Tabs label="Bagian grup" tabs={[['', 'Ringkasan'], ['fitur', 'Fitur'], ['moderasi', 'Moderasi'], ['anggota', 'Anggota'], ['jadwal', `Jadwal${g.schedules.length ? ` ${g.schedules.length}` : ''}`]]} />

      {#if param('bagian') === 'fitur'}
        {@render switches(g, false)}
        <section class="mt-8" aria-labelledby="sambut"><h2 id="sambut" class="mb-2">Teks sambutan dan perpisahan</h2>
          <ul class="rows">{#each [[false, 'Sambutan', g.welcome], [true, 'Perpisahan', g.leave]] as const as [leaving, name, n] (name)}
            <li class="row"><span class="min-w-0 grow">{name}<span class="block truncate text-soft">{n.text || 'Teks bawaan'}</span></span><button class="btn" onclick={() => editNotice(g, leaving)}>Ubah</button></li>{/each}</ul></section>
        <WordList title="Perintah yang dimatikan di sini" hint="Di grup lain perintahnya tetap jalan." items={g.commands} placeholder="nama perintah" change={list('commands')} onsaved={group.reload} />
      {:else if param('bagian') === 'moderasi'}
        {#if g.live && !g.botAdmin}<p class="note mb-4">Bot bukan admin, jadi pilihan di bawah tersimpan tapi baru jalan setelah bot dijadikan admin.</p>{/if}
        <div class="rows mb-0 border-b-0"><div class="row flex-wrap"><label class="min-w-0 grow basis-48" for="antilink">Antitautan<span class="block text-soft">Untuk pesan berisi tautan terlarang</span></label>
          <select id="antilink" class="field w-auto max-sm:w-full" value={g.antilink} onchange={(e) => antilink(g, e.currentTarget)}><option value="off">Biarkan</option><option value="on">Hapus pesannya</option><option value="kick">Hapus dan keluarkan</option></select></div></div>
        {@render switches(g, true)}
        <WordList title="Tautan terlarang" hint="Kosong berarti semua tautan dianggap terlarang." items={g.links} placeholder="contoh.com" change={list('links')} onsaved={group.reload} />
        <WordList title="Kata kasar" hint="Dipakai oleh Filter Bahasa di grup ini." items={g.badwords} placeholder="satu kata" change={list('badwords')} onsaved={group.reload} />
      {:else if param('bagian') === 'anggota'}
        <Anggota {id} name={g.name} botAdmin={g.botAdmin} />
      {:else if param('bagian') === 'jadwal'}
        <Jadwal {path} list={g.schedules} onsaved={group.reload} />
      {:else}
        <div class="gap-x-12 xl:grid xl:grid-cols-2"><div class="min-w-0">
        <section aria-labelledby="ramai"><h2 id="ramai" class="mb-3">Pesan per hari</h2>
          {#if g.days.length}<Bars label="Pesan per hari" days={g.days.slice(-7).map((d) => ({ day: d.day, value: d.messages }))} />{:else}<p class="note">Belum ada pesan yang dihitung.</p>{/if}</section>
        <section class="mt-8" aria-labelledby="jam"><h2 id="jam" class="mb-3">Jam ramai</h2>
          {#if g.hourDays}<Chart label="Pesan per jam" points={g.hours.map((n, h) => ({ name: `${String(h).padStart(2, '0')}.00`, value: n / g.hourDays }))} show={(n) => `rata-rata ${number(Math.round(n * 10) / 10)} pesan`} />
            <p class="num mt-2 text-soft">Paling ramai sekitar pukul {String(g.hours.indexOf(Math.max(...g.hours))).padStart(2, '0')}.00 WIB, dari {g.hourDays} hari terakhir.</p>
          {:else}<p class="note">Mulai dihitung sejak versi ini dipasang. Isi setelah ada obrolan.</p>{/if}</section>
        {#if g.top.length}<section class="mt-8" aria-labelledby="aktif"><h2 id="aktif" class="mb-2">Paling aktif sejak dihitung</h2>
          <ol class="rows num">{#each g.top as m (m.id)}<li><a class="row" href="/user/{m.id}"><span class="min-w-0 grow truncate">{m.name || m.number}</span><span class="text-soft">{number(m.messages)} pesan</span></a></li>{/each}</ol></section>{/if}

        </div><div class="min-w-0">
        <section class="max-xl:mt-8" aria-labelledby="info"><h2 id="info" class="mb-2">Info grup</h2>
          <div class="rows">
            <div class="row"><span class="min-w-0 grow">Nama<span class="block truncate text-soft">{g.name}</span></span><button class="btn" disabled={!g.botAdmin} onclick={() => { what = 'name'; text = g.name; editOpen = true; }}>Ubah</button></div>
            <div class="row"><span class="min-w-0 grow">Deskripsi<span class="block text-soft wrap-break-word line-clamp-3">{g.description || 'Kosong'}</span></span><button class="btn" disabled={!g.botAdmin} onclick={() => { what = 'description'; text = g.description.replaceAll('\n', ' '); editOpen = true; }}>Ubah</button></div>
            <div class="row"><span class="grow">Foto</span><label class="btn focus-within:outline-2 focus-within:outline-offset-2 focus-within:outline-accent {g.botAdmin ? '' : 'pointer-events-none border-line text-soft'}">Ganti<input class="sr-only" type="file" accept="image/png,image/jpeg,image/webp" disabled={!g.botAdmin} onchange={(e) => photo(e.currentTarget, g)} /></label></div>
            <div class="row flex-wrap"><span class="min-w-0 grow basis-48">Tautan undangan{#if invite}<span class="block text-soft wrap-anywhere select-all">{invite}</span>{/if}</span>{#if !invite}<button class="btn" disabled={!g.botAdmin} onclick={showInvite}>Lihat</button>{/if}<button class="btn" disabled={!g.botAdmin} onclick={() => resetInvite(g)}>Buat baru</button></div>
            {#if g.label}<div class="row"><span class="min-w-0 grow">Label bot<span class="block truncate text-soft">{g.label.mode === 'off' ? 'Tidak tampil' : g.label.shown || 'Belum ada tulisan'}{g.label.expiresAt ? `, sampai ${when(g.label.expiresAt)}` : g.label.inherited ? ', ikut setelan semua grup' : ''}</span></span><button class="btn" onclick={() => (labelOpen = true)}>Ubah</button></div>{/if}
          </div>
          {#if g.live && !g.botAdmin}<p class="mt-2 text-soft">Tombol yang mati butuh bot jadi admin di grup ini.</p>{/if}
          {#if g.created > 0}<p class="mt-2 text-soft">Dibuat {when(g.created)}.</p>{/if}</section>
        <section class="mt-8 flex flex-wrap gap-2" aria-label="Tindakan lain">
          <button class="btn" disabled={!g.botAdmin} onclick={() => setOpen(g)}>{g.closed ? 'Buka grup' : 'Tutup grup'}</button>
          <a class="btn" href="/ai/chat/{id}">Obrolan AI di sini</a>
          <button class="btn btn-bad" onclick={() => forget(g)}>Hapus data grup</button>
          <button class="btn btn-bad" onclick={() => leave(g)}>Keluar dari grup</button>
        </section>
        </div></div>
      {/if}
    </Page>

    {#if g.label}<LabelSheet title="Label bot di {g.name}" path="{path}/label" max={30} inheritable mode={g.label.inherited ? '' : g.label.mode} text={g.label.text} bind:open={labelOpen} onsaved={group.reload} />{/if}
    <Sheet title={what === 'name' ? 'Ganti nama grup' : 'Ganti deskripsi grup'} label="Ganti untuk semua anggota" done="Info grup diganti." bind:open={editOpen} ready={!!text.trim()} run={(o) => send('PATCH', `${path}/info`, { what, value: text }, o)} onsaved={group.reload}>
      <label class="flex flex-col gap-1.5">{what === 'name' ? 'Nama' : 'Deskripsi'}<input class="field" bind:value={text} maxlength={what === 'name' ? 100 : 512} /></label>
    </Sheet>
    <Sheet title={leaveNotice ? 'Pesan perpisahan' : 'Pesan sambutan'} label="Simpan" done="Pesannya disimpan." bind:open={noticeOpen} run={(o) => send('PATCH', `${path}/notice`, { leave: leaveNotice, type: noticeType, text }, o)} onsaved={group.reload}>
      <label class="flex flex-col gap-1.5">Bentuk<select class="field" bind:value={noticeType}>{#each types as [value, name] (value)}<option {value}>{name}</option>{/each}</select></label>
      <label class="flex flex-col gap-1.5">Teks<textarea class="field" bind:value={text} maxlength="4000"></textarea></label>
      <p class="text-soft">Penanda yang bisa dipakai: &lt;members&gt;, &lt;subject&gt;, &lt;desc&gt;. {leaveNotice ? '' : 'Menyimpan juga menyalakan sambutan. '}Teks kosong berarti teksnya tidak berubah.</p>
    </Sheet>
  {/snippet}
</Load>
