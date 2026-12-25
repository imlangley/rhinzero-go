<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param } from '../../lib/router.svelte.ts';
  import type { Pricing, Spending } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Icon from '../../ui/Icon.svelte';
  import Page from '../../ui/Page.svelte';
  import Pick from '../../ui/Pick.svelte';
  import Search from '../../ui/Search.svelte';
  import Sheet from '../../ui/Sheet.svelte';
  import Transaksi from './Transaksi.svelte';

  const days = $derived(param('hari') || '7');
  const spending = resource<Spending[]>(() => `/spending?days=${days}`);
  const pricing = resource<Pricing>(() => '/pricing');
  interface Item { kind: 'command' | 'plan' | 'topup'; key: string; name: string; amount: number; price: number; changed: boolean }
  let item = $state.raw<Item>({ kind: 'command', key: '', name: '', amount: 0, price: 0, changed: false });
  let editing = $state(false);
  let amount = $state<number>();
  let price = $state<number>();
  let find = $state('');
  function edit(i: Item) {
    item = i;
    amount = i.amount;
    price = i.price;
    editing = true;
  }
  const values = (n: number, rp: number) => ({ kind: item.kind, key: item.key, cost: n, limit: n, credit: n, price: rp });
  async function reset() {
    editing = false;
    await act({ label: 'Kembalikan', done: 'Kembali ke harga bawaan.', run: (o) => send('PUT', '/prices', { kind: item.kind, key: item.key, reset: true }, o) });
    await pricing.reload();
  }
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
    <p class="mb-2 text-soft">Langsung berlaku setelah disimpan. Jatah yang sudah terpakai tidak berubah.</p>
    <Load from={pricing}>
      {#snippet children(p)}
        <ul class="rows num gap-x-12 xl:grid xl:grid-cols-2 xl:divide-y-0 xl:*:-mb-px xl:*:border-b xl:*:border-line">
          {#each p.plans as plan (plan.Key)}<li class="row"><span class="min-w-0 grow">Paket {plan.Name}{#if plan.changed}{' '}<span class="tag">diubah</span>{/if}<span class="block text-soft">{plan.Unlimited ? 'tanpa batas, khusus owner' : `${number(plan.CreditLimit)} kredit per 12 jam, ${rupiah(plan.Price)}`}</span></span>
            {#if !plan.Unlimited}<button class="btn" aria-label="Ubah paket {plan.Name}" onclick={() => edit({ kind: 'plan', key: plan.Key, name: `Paket ${plan.Name}`, amount: plan.CreditLimit, price: plan.Price, changed: plan.changed })}>Ubah</button>{/if}</li>{/each}
          {#each p.topups as t (t.Key)}<li class="row"><span class="min-w-0 grow">Isi ulang {t.Name}{#if t.changed}{' '}<span class="tag">diubah</span>{/if}<span class="block text-soft">{number(t.Credit)} kredit, {rupiah(t.Price)}</span></span>
            <button class="btn" aria-label="Ubah isi ulang {t.Name}" onclick={() => edit({ kind: 'topup', key: t.Key, name: `Isi ulang ${t.Name}`, amount: t.Credit, price: t.Price, changed: t.changed })}>Ubah</button></li>{/each}</ul>
        <h3 class="mt-6 mb-2">Harga perintah</h3>
        <p class="mb-3 text-soft">Ketuk perintah untuk mengubah harganya. Obrolan AI tanpa perintah tetap 1 kredit untuk teks dan 5 untuk gambar atau suara.</p>
        <div class="mb-3 flex"><Search label="Cari perintah" value={find} onsearch={(t) => (find = t)} /></div>
        <ul class="num gap-x-8 sm:columns-2 lg:columns-3">{#each p.commands.filter((c) => c.name.includes(find.trim().toLowerCase().replace(/^\./, ''))) as c (c.name)}<li class="break-inside-avoid border-b border-line">
          {#if c.fixed}<span class="flex min-h-11 items-center justify-between px-2 text-soft"><span>{c.name}</span>gratis</span>
          {:else}<button class="flex min-h-11 w-full items-center justify-between rounded-md px-2 hover:bg-sunken" onclick={() => edit({ kind: 'command', key: c.name, name: '.' + c.name, amount: c.cost, price: 0, changed: c.changed })}><span>{c.name}{#if c.changed}{' '}<span class="tag">diubah</span>{/if}</span><span class="font-medium">{c.cost || 'gratis'}</span></button>{/if}</li>{/each}</ul>
      {/snippet}
    </Load>
  </section>
</Page>

<Sheet title="Harga {item.name}" label="Simpan" done="Harga disimpan." bind:open={editing} ready={amount !== undefined && price !== undefined} run={(o) => send('PUT', '/prices', values(amount!, price!), o)} onsaved={pricing.reload}>
  <label class="flex flex-col gap-1.5">{item.kind === 'command' ? 'Kredit sekali pakai' : item.kind === 'plan' ? 'Kredit per 12 jam' : 'Isi kredit'}<input class="field num" type="number" inputmode="numeric" min={item.kind === 'command' ? 0 : 1} max={item.kind === 'command' ? 1000 : undefined} step="1" required bind:value={amount} /></label>
  {#if item.kind !== 'command'}<label class="flex flex-col gap-1.5">Harga dalam rupiah<input class="field num" type="number" inputmode="numeric" min="0" step="1" required bind:value={price} /></label>{/if}
  {#if item.changed}<button type="button" class="btn self-start" onclick={reset}>Kembali ke harga bawaan</button>{/if}
</Sheet>

<style>
  progress { appearance: none; border: 0; border-radius: 9px; overflow: hidden; background: var(--color-sunken); }
  progress::-webkit-progress-bar { background: var(--color-sunken); }
  progress::-webkit-progress-value { background: var(--color-accent); }
  progress::-moz-progress-bar { background: var(--color-accent); }
</style>
