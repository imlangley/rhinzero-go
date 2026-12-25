<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send, type CallOptions } from '../../lib/api.ts';
  import { bytes } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { BotMenu } from '../../lib/types.ts';
  import FileButton from '../../ui/FileButton.svelte';
  import Load from '../../ui/Load.svelte';
  import Sheet from '../../ui/Sheet.svelte';
  import WordList from '../../ui/WordList.svelte';

  const page = resource<BotMenu>(() => '/menu');
  let sending = $state(false);
  let adding = $state(false);
  let name = $state('');
  let phone = $state('');
  let voicing = $state(false);
  let voices = $state('');
  let voice = $state('');

  async function upload(form: FormData, file: string) {
    await act({ title: 'Ganti gambar menu?', detail: `Semua yang membuka menu bot langsung melihat ${file}.`, label: 'Ganti', done: 'Gambar menu diganti.', run: async (o) => {
      sending = true;
      try { await send('POST', '/menu/media', form, o); } finally { sending = false; }
    } });
    await page.reload();
  }
  async function reset() {
    await act({ title: 'Pakai gambar bawaan lagi?', detail: 'Gambar atau video yang sekarang dihapus dari server.', label: 'Pakai bawaan', done: 'Menu memakai gambar bawaan.', run: (o) => send('DELETE', '/menu/media', undefined, o) });
    await page.reload();
  }
  async function drop(c: BotMenu['contacts'][number]) {
    await act({ title: `Hapus kontak ${c.name || c.number}?`, detail: 'Kontak ini tidak lagi dikirim oleh .owner.', label: 'Hapus', danger: true, done: 'Kontak dihapus.', run: (o) => send('DELETE', `/menu/contacts/${c.id}`, undefined, o) });
    await page.reload();
  }
</script>

<div class="max-w-3xl">
  <Load from={page}>
    {#snippet children(d)}
      <section aria-labelledby="gambar">
        <h2 id="gambar" class="mb-2">Gambar menu</h2>
        {#if d.media}
          <!-- The address changes with the size, so a new picture is not the old one from memory. -->
          {#if d.media === 'image'}<img src="/api/v1/menu/media?{d.mediaBytes}" alt="Gambar menu sekarang" class="mb-3 max-h-64 max-w-full rounded-md bg-sunken" />
          {:else}<video src="/api/v1/menu/media?{d.mediaBytes}" controls muted preload="metadata" class="mb-3 max-h-64 max-w-full rounded-md bg-sunken"></video>{/if}
        {/if}
        <p class="mb-3 text-soft">{d.media ? `${d.media === 'image' ? 'Gambar' : 'Video'} sendiri, ${bytes(d.mediaBytes)}.` : 'Memakai gambar bawaan.'} Gambar sampai 8 MB, atau video MP4 sampai 32 MB dan 60 detik.</p>
        <div class="flex flex-wrap gap-2"><FileButton label={sending ? 'Mengirim…' : 'Pilih gambar atau video'} accept="image/png,image/jpeg,image/webp,video/mp4" disabled={sending} onfile={upload} />{#if d.media}<button class="btn" onclick={reset}>Pakai bawaan</button>{/if}</div>
        <p class="mt-3 text-soft">Bentuk menu dan kanal diatur di <a class="text-accent underline" href="/sistem/setelan">Setelan bot</a>.</p>
      </section>

      <section class="mt-8" aria-labelledby="kontak">
        <div class="mb-2 flex flex-wrap items-center gap-3"><h2 id="kontak" class="grow">Kontak owner</h2><button class="btn" onclick={() => { name = phone = ''; adding = true; }}>Tambah kontak</button></div>
        {#if d.contacts.length}
          <ul class="rows num">{#each d.contacts as c (c.id)}<li class="row"><span class="min-w-0 grow"><span class="block truncate">{c.name || 'Tanpa nama'}</span><span class="text-soft">{c.number}</span></span><button class="btn btn-bad" onclick={() => drop(c)}>Hapus</button></li>{/each}</ul>
        {:else}<p class="text-soft">Belum diatur, jadi .owner mengirim nomor owner bot.</p>{/if}
      </section>

      <WordList title="Tautan grup" hint="Undangan grup yang disimpan bot, sama dengan .listlinkgc." items={d.groupLinks} placeholder="https://chat.whatsapp.com/…" change={(url, add) => (o: CallOptions) => send(add ? 'POST' : 'DELETE', '/menu/group-links', { url }, o)} onsaved={page.reload} />

      <section class="mt-8" aria-labelledby="suara">
        <div class="mb-2 flex flex-wrap items-center gap-3"><h2 id="suara" class="grow">Suara AI</h2><button class="btn" onclick={() => { voices = d.ownVoices ? d.voices.join('\n') : ''; voice = d.voice; voicing = true; }}>Ubah suara</button></div>
        <p class="wrap-break-word">{d.voices.join(', ')}</p>
        <p class="mt-1 text-soft">{d.ownVoices ? 'Daftar sendiri.' : 'Daftar bawaan.'} {d.voice ? `AI memakai ${d.voice}.` : 'AI memakai bella.'}</p>
      </section>
    {/snippet}
  </Load>
</div>

<Sheet title="Kontak owner baru" label="Tambah" done="Kontak ditambah." bind:open={adding} ready={!!name.trim() && phone.trim().length > 7} run={(o) => send('POST', '/menu/contacts', { name, number: phone }, o)} onsaved={page.reload}>
  <label class="flex flex-col gap-1.5">Nama<input class="field" bind:value={name} maxlength="60" autocomplete="off" /></label>
  <label class="flex flex-col gap-1.5">Nomor WhatsApp<input class="field num" type="tel" bind:value={phone} placeholder="628xxxxxxxxxx" autocomplete="off" /></label>
</Sheet>
<Sheet title="Suara AI" label="Simpan" done="Suara disimpan. Perintah suara baru berlaku setelah bot restart." bind:open={voicing} run={(o) => send('PUT', '/menu/voices', { voices: voices.split('\n'), voice }, o)} onsaved={page.reload}>
  <label class="flex flex-col gap-1.5">Daftar suara, satu per baris. Kosong berarti bawaan<textarea class="field" bind:value={voices} autocapitalize="none" spellcheck="false"></textarea></label>
  <label class="flex flex-col gap-1.5">Suara yang dipakai AI<input class="field" bind:value={voice} placeholder="Kosong berarti bella" autocapitalize="none" autocomplete="off" /></label>
</Sheet>
