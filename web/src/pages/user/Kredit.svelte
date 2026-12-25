<script lang="ts">
  import { number } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param } from '../../lib/router.svelte.ts';
  import type { Pricing, Spending } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Icon from '../../ui/Icon.svelte';
  import Page from '../../ui/Page.svelte';
  import Pick from '../../ui/Pick.svelte';
  import Transaksi from './Transaksi.svelte';

  const days = $derived(param('hari') || '7');
  const spending = resource<Spending[]>(() => `/spending?days=${days}`);
  const pricing = resource<Pricing>(() => '/pricing');
  const rupiah = (n: number) => (n ? `Rp${number(n)}` : 'gratis');
</script>

<Page title="Kredit" back="/user" wide>
  {#snippet tools()}<a class="btn" href="/api/v1/transactions.csv?days=30" download><Icon name="save" />Unduh CSV 30 hari</a>{/snippet}

  <section aria-labelledby="boros">
    <div class="mb-2 flex flex-wrap items-center justify-between gap-x-3 gap-y-2"><h2 id="boros">Perintah paling banyak memakan kredit</h2><Pick label="Rentang" name="hari" options={[['', '7 hari'], ['1', '1 hari'], ['30', '30 hari'], ['365', '1 tahun']]} /></div>
    <Load from={spending}>
      {#snippet children(list)}
        {#if list.length}
          <ol class="rows num">{#each list as s (s.command)}<li class="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-4 gap-y-1 py-2.5"><span class="font-medium">{s.command} <span class="font-normal text-soft">{number(s.runs)} kali</span></span><span>{number(s.credits)}</span>
            <progress class="col-span-2 h-1 w-full" max={list[0]?.credits || 1} value={s.credits} aria-hidden="true"></progress></li>{/each}</ol>
        {:else}<p class="note">Belum ada kredit terpakai di rentang ini.</p>{/if}
      {/snippet}
    </Load>
  </section>

  <section class="mt-8" aria-labelledby="transaksi">
    <div class="mb-2 flex items-center justify-between gap-3"><h2 id="transaksi">Transaksi</h2><Pick label="Status" name="status" options={[['', 'Semua status'], ['committed', 'Selesai'], ['refunded', 'Dikembalikan'], ['reserved', 'Dipesan'], ['expired', 'Kedaluwarsa']]} /></div>
    <Transaksi status={param('status')} />
  </section>

  <section class="mt-8" aria-labelledby="harga">
    <h2 id="harga">Harga</h2>
    <p class="mb-2 text-soft">Hanya bisa dilihat. Nilainya diatur di kode bot.</p>
    <Load from={pricing}>
      {#snippet children(p)}
        <ul class="rows num">{#each p.plans as plan (plan.Key)}<li class="flex justify-between gap-4 py-2.5"><span>Paket {plan.Name}</span><span class="text-soft">{plan.Unlimited ? 'tanpa batas, khusus owner' : `${number(plan.CreditLimit)} kredit per 12 jam, ${rupiah(plan.Price)}`}</span></li>{/each}
          {#each p.topups as t (t.Key)}<li class="flex justify-between gap-4 py-2.5"><span>Isi ulang {t.Name}</span><span class="text-soft">{number(t.Credit)} kredit, {rupiah(t.Price)}</span></li>{/each}</ul>
        <details class="mt-4"><summary class="min-h-11 py-2.5 font-medium text-accent">Harga {number(p.commands.length)} perintah</summary>
          <ul class="num mt-2 gap-x-8 sm:columns-2 lg:columns-3">{#each p.commands as c (c.name)}<li class="flex justify-between border-b border-line py-1.5"><span>{c.name}</span><span class="text-soft">{c.cost || 'gratis'}</span></li>{/each}</ul></details>
      {/snippet}
    </Load>
  </section>
</Page>

<style>
  progress { appearance: none; border: 0; border-radius: 9px; overflow: hidden; background: var(--color-sunken); }
  progress::-webkit-progress-bar { background: var(--color-sunken); }
  progress::-webkit-progress-value { background: var(--color-accent); }
  progress::-moz-progress-bar { background: var(--color-accent); }
</style>
