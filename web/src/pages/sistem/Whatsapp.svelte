<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number, span, when } from '../../lib/format.ts';
  import { on } from '../../lib/live.svelte.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { WhatsApp } from '../../lib/types.ts';
  import { stateName } from '../../lib/whatsapp.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  // The QR changes every few seconds while the bot waits to be linked.
  const page = resource<WhatsApp>(() => '/whatsapp', 10_000);
  $effect(() => on('state', () => void page.reload()));
  const since = $derived(page.data?.changes.find((c) => c.state === page.data?.state)?.at ?? 0);

  async function reconnect() {
    await act({ label: 'Sambungkan ulang', done: 'Bot sedang menyambung ulang.', run: (o) => send('POST', '/whatsapp/reconnect', undefined, o) });
    await page.reload();
  }
  let asking = $state(false);
  async function link(path: string, done: string) {
    asking = true;
    await act({ label: 'Tautkan', done, run: (o) => send('POST', path, undefined, o) });
    await page.reload();
    asking = false;
  }
</script>

<Page title="WhatsApp" back="/sistem">
  <Load from={page} rows={6}>
    {#snippet children(d)}
      <div class="flex flex-wrap items-center gap-x-4 gap-y-3">
        <p class="num min-w-0 grow text-lg font-semibold"><span class="mr-2.5 inline-block size-2.5 rounded-full {d.state === 'connected' ? 'bg-good' : 'bg-bad'}" aria-hidden="true"></span>{stateName(d.state)}<span class="block text-[0.9375rem] font-normal text-soft">{d.number}{since ? `${d.number ? ', ' : ''}${Date.now() - since < 60_000 ? 'baru saja' : `sudah ${span(Date.now() - since)}`}` : ''}</span></p>
        {#if !d.waiting}<button class="btn" onclick={reconnect}>Sambungkan ulang</button>{/if}
      </div>

      {#if d.history}<p class="note bg-fill num mt-6">{number(d.history)} pesan lama dari HP sudah tersimpan. Jangan restart bot selama angka ini masih bertambah.</p>{/if}

      {#if d.waiting}
        <section class="mt-8" aria-labelledby="pasang">
          <h2 id="pasang">Pasangkan nomor bot</h2>
          <p class="mb-4 max-w-[60ch] text-soft">Di HP nomor bot, buka WhatsApp, lalu Perangkat tertaut, lalu Tautkan perangkat. Siapa pun yang memindai ini menautkan akunnya ke bot, jadi jangan dibagikan.</p>
          {#if d.code}<p class="mb-4">Kode: <b class="font-mono text-2xl tracking-wider">{d.code}</b></p>{/if}
          {#if d.qr}<img src="/api/v1/whatsapp/qr?{page.at}" alt="QR untuk menautkan nomor bot" width="288" height="288" class="rounded-md bg-white p-2" />{/if}
          {#if !d.code && !d.qr}<p class="mb-4">QR dan kode sudah tidak berlaku. Buat yang baru saat HP sudah siap.</p>{/if}
          <div class="mt-4 flex flex-wrap gap-2">
            <button class="btn" disabled={asking} onclick={() => link('/whatsapp/code', 'Kode sudah dibuat.')}>{asking ? 'Menunggu WhatsApp…' : 'Pakai kode'}</button>
            <button class="btn" disabled={asking} onclick={() => link('/whatsapp/reconnect', 'QR baru sedang dibuat.')}>QR baru</button>
          </div>
          <p class="mt-4 max-w-[60ch] text-soft">Untuk kode: di layar pindai HP, pilih Tautkan dengan nomor telepon. Kode dan QR berlaku sekitar 2,5 menit. Setelah tertaut, bot restart sendiri lalu HP mengirim pesan lama, jadi biarkan WhatsApp di HP terbuka.</p>
        </section>
      {/if}

      <section class="mt-8" aria-labelledby="ubah">
        <h2 id="ubah" class="mb-2">Riwayat sambungan</h2>
        {#if d.changes.length}
          <ol class="rows num">{#each d.changes as c, i (c.at + c.state + i)}<li class="row"><span class="grow">{stateName(c.state)}</span><span class="text-soft">{when(c.at)}</span></li>{/each}</ol>
        {:else}<p class="text-soft">Belum ada perubahan yang tercatat.</p>{/if}
      </section>
      <p class="mt-6 text-soft">Keluar dari WhatsApp dan menghapus sesi sengaja tidak ada di panel.</p>
    {/snippet}
  </Load>
</Page>
