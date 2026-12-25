<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { span, when } from '../../lib/format.ts';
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
    await act({ title: 'Sambungkan ulang WhatsApp?', detail: 'Bot berhenti menjawab beberapa detik, lalu tersambung lagi dengan sesi yang sama.', label: 'Sambungkan ulang', done: 'Bot sedang menyambung ulang.', run: (o) => send('POST', '/whatsapp/reconnect', undefined, o) });
    await page.reload();
  }
</script>

<Page title="WhatsApp" back="/sistem">
  <Load from={page} rows={6}>
    {#snippet children(d)}
      <div class="flex flex-wrap items-center gap-x-4 gap-y-3">
        <p class="num min-w-0 grow text-lg font-semibold"><span class="mr-2.5 inline-block size-2.5 rounded-full {d.state === 'connected' ? 'bg-good' : 'bg-bad'}" aria-hidden="true"></span>{stateName(d.state)}<span class="block text-[0.9375rem] font-normal text-soft">{d.number}{since ? `${d.number ? ', ' : ''}${Date.now() - since < 60_000 ? 'baru saja' : `sudah ${span(Date.now() - since)}`}` : ''}</span></p>
        <button class="btn" onclick={reconnect}>Sambungkan ulang</button>
      </div>

      {#if d.code || d.qr}
        <section class="mt-8" aria-labelledby="pasang">
          <h2 id="pasang">Pasangkan nomor bot</h2>
          <p class="mb-4 max-w-[60ch] text-soft">Di HP nomor bot, buka WhatsApp, lalu Perangkat tertaut, lalu Tautkan perangkat. Siapa pun yang memindai ini menautkan akunnya ke bot, jadi jangan dibagikan.</p>
          {#if d.code}<p class="mb-4">Kode: <b class="font-mono text-2xl tracking-wider">{d.code}</b></p>{/if}
          {#if d.qr}<img src="/api/v1/whatsapp/qr?{page.at}" alt="QR untuk menautkan nomor bot" width="288" height="288" class="rounded-md bg-white p-2" />{/if}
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
