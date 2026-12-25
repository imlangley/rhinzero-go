<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { Settings } from '../../lib/types.ts';
  import LabelSheet from '../../ui/LabelSheet.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import SettingRows from '../../ui/SettingRows.svelte';
  import Sheet from '../../ui/Sheet.svelte';

  const page = resource<Settings>(() => '/settings');
  const groups = $derived([...new Set(page.data?.settings.map((s) => s.group))].filter((g) => g !== 'AI'));
  let offlineOpen = $state(false);
  let reason = $state('');
  let aboutOpen = $state(false);
  let ownerNumber = $state('');
  let uploading = $state(false);

  async function online() {
    await act({ label: 'Nyalakan', done: 'Bot online lagi.', run: (o) => send('POST', '/offline', { on: false }, o) });
    await page.reload();
  }
  async function photo(input: HTMLInputElement) {
    const file = input.files?.[0];
    input.value = '';
    if (!file) return;
    const form = new FormData();
    form.set('file', file);
    await act({ title: 'Ganti foto profil bot?', detail: `Semua orang langsung melihat foto baru: ${file.name}.`, label: 'Ganti foto', done: 'Foto profil diganti.', run: async (o) => {
      uploading = true;
      try { await send('POST', '/bot-photo', form, o); } finally { uploading = false; }
    } });
  }
  async function addOwner(e: SubmitEvent) {
    e.preventDefault();
    const number = ownerNumber.trim();
    if (await act({ title: `Jadikan ${number} owner?`, detail: 'Owner bisa mengubah semua setelan bot dan memakai semua perintah tanpa batas.', label: 'Jadikan owner', word: 'OWNER', done: 'Owner ditambah.', run: (o) => send('POST', '/owners', { number }, o) })) ownerNumber = '';
    await page.reload();
  }
  async function dropOwner(o: Settings['owners'][number]) {
    await act({ title: `Hapus owner ${o.number}?`, detail: 'Nomor ini kembali jadi user biasa.', label: 'Hapus owner', word: 'OWNER', done: 'Owner dihapus.', run: (opts) => send('DELETE', `/owners/${o.id}`, undefined, opts) });
    await page.reload();
  }
</script>

<Page title="Setelan bot" back="/sistem" lead="Sama dengan .set di WhatsApp. Perubahan langsung berlaku.">
  <Load from={page} rows={12}>
    {#snippet children(p)}
      <section aria-labelledby="hadir">
        <h2 id="hadir" class="mb-2">Kehadiran</h2>
        <div class="rows">
          <div class="row flex-wrap"><span class="min-w-0 grow">Mode offline<span class="block text-soft wrap-break-word">{p.offline.on ? `Sejak ${when(p.offline.since)}. Alasan: ${p.offline.reason}` : 'Saat nyala, orang yang chat diberi tahu kamu sedang tidak ada.'}</span></span>
            {#if p.offline.on}<button class="btn" onclick={online}>Online lagi</button>{:else}<button class="btn" onclick={() => { reason = ''; offlineOpen = true; }}>Offline</button>{/if}</div>
          {#if p.about}<div class="row flex-wrap"><span class="min-w-0 grow">About<span class="block text-soft wrap-break-word">{p.about.mode === 'off' ? 'Tidak tampil' : p.about.shown || 'Belum ada tulisan'}{p.about.expiresAt ? `, sampai ${when(p.about.expiresAt)}` : ''}</span></span><button class="btn" onclick={() => (aboutOpen = true)}>Ubah</button></div>{/if}
          <div class="row flex-wrap"><span class="grow">Foto profil<span class="block text-soft">JPG, PNG, atau WebP sampai 10 MB</span></span>
            <label class="btn focus-within:outline-2 focus-within:outline-offset-2 focus-within:outline-accent">{uploading ? 'Mengirim…' : 'Pilih foto'}<input class="sr-only" type="file" accept="image/png,image/jpeg,image/webp" disabled={uploading} onchange={(e) => photo(e.currentTarget)} /></label></div>
        </div>
      </section>

      {#each groups as g (g)}
        <section class="mt-8" aria-labelledby="g-{g}"><h2 id="g-{g}" class="mb-2">{g}</h2><SettingRows from={page} group={g} /></section>
      {/each}
      <p class="mt-3 text-soft">Batas dan ingatan AI ada di <a class="text-accent underline" href="/ai">halaman AI</a>.</p>

      <section class="mt-8" aria-labelledby="owner">
        <h2 id="owner" class="mb-2">Owner</h2>
        <ul class="rows num">
          {#each p.owners as o (o.id)}<li class="row"><span class="grow">{o.number}</span>{#if o.fromServer}<span class="text-soft">diatur di .env</span>{:else}<button class="btn btn-bad" onclick={() => dropOwner(o)}>Hapus</button>{/if}</li>{/each}
        </ul>
        <form class="mt-3 flex gap-2" onsubmit={addOwner}><input class="field num" type="tel" aria-label="Nomor owner baru" placeholder="628xxxxxxxxxx" bind:value={ownerNumber} autocomplete="off" required /><button class="btn" disabled={ownerNumber.trim().length < 8}>Tambah</button></form>
      </section>

      <Sheet title="Aktifkan mode offline?" label="Aktifkan" done="Mode offline aktif." bind:open={offlineOpen} run={(o) => send('POST', '/offline', { on: true, reason }, o)} onsaved={page.reload}>
        <label class="flex flex-col gap-1.5">Alasan, dibaca orang yang chat<input class="field" bind:value={reason} maxlength="500" /></label>
      </Sheet>
      {#if p.about}<LabelSheet title="About bot" path="/about" max={139} mode={p.about.mode} text={p.about.text} bind:open={aboutOpen} onsaved={page.reload} />{/if}
    {/snippet}
  </Load>
</Page>
