<script lang="ts">
  import { get, query, send, type CallOptions } from '../../lib/api.ts';
  import { say, toast } from '../../lib/actions.svelte.ts';
  import { number, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param } from '../../lib/router.svelte.ts';
  import { near } from '../../lib/seen.ts';
  import type { Result, User } from '../../lib/types.ts';
  import Avatar from '../../ui/Avatar.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Pick from '../../ui/Pick.svelte';
  import Results from '../../ui/Results.svelte';
  import Search from '../../ui/Search.svelte';
  import Sheet from '../../ui/Sheet.svelte';
  import { lengths, plans } from './plans.ts';

  type Users = { list: User[]; total: number };
  let text = $state('');
  let busy = $state(false);
  let picking = $state(false);
  let picked = $state<string[]>([]);
  let open = $state(false);
  let what = $state<'plan' | 'credit'>('plan');
  let plan = $state('free');
  let days = $state(0);
  let amount = $state<number>();
  let reason = $state('');
  let results = $state<Result[]>([]);
  const path = (offset = 0) => '/users' + query({ q: text, plan: param('paket'), show: param('tampil'), sort: param('urut'), offset: offset || undefined });
  const users = resource<Users>(() => path());

  async function more() {
    const now = users.data;
    if (!now || busy) return;
    busy = true;
    try {
      const next = await get<Users>(path(now.list.length));
      const known = new Set(now.list.map((u) => u.id));
      users.set({ total: next.total, list: [...now.list, ...next.list.filter((u) => !known.has(u.id))] });
    } catch (err) {
      toast(say(err), { bad: true });
    }
    busy = false;
  }
  const atEnd = near(more);
  const pickable = $derived((users.data?.list ?? []).filter((u) => !u.owner));
  const allPicked = $derived(pickable.length > 0 && pickable.every((u) => picked.includes(u.id)));
  function stop() {
    picking = false;
    picked = [];
  }
  const run = async (o: CallOptions) => {
    results = await send<Result[]>('POST', '/users/bulk', what === 'plan' ? { ids: picked, plan, days: plan === 'free' ? 0 : days } : { ids: picked, amount, reason }, o);
  };
</script>

<Page title="User" wide>
  {#snippet tools()}<a class="btn" href="/user/kredit">Riwayat kredit</a><button class="btn" onclick={() => (picking ? stop() : (picking = true))}>{picking ? 'Selesai memilih' : 'Pilih banyak'}</button>{/snippet}
  <div class="mb-4 flex flex-col gap-2 lg:flex-row">
    <Search label="Cari nama atau nomor" value={text} onsearch={(t) => (text = t)} />
    <div class="flex flex-wrap gap-2 lg:flex-nowrap">
      <Pick label="Paket" name="paket" options={[['', 'Semua paket'], ['free', 'Free'], ['lite', 'Lite'], ['plus', 'Plus'], ['pro', 'Pro'], ['vip', 'VIP']]} />
      <Pick label="Tampilkan" name="tampil" options={[['', 'Semua user'], ['banned', 'Diblokir'], ['idle', 'Diam 30 hari'], ['ending', 'Paket hampir habis']]} />
      <Pick label="Urutkan" name="urut" options={[['', 'Terakhir aktif'], ['credits', 'Kredit tetap'], ['xp', 'XP'], ['name', 'Nama']]} />
    </div>
  </div>
  <Results bind:list={results} what="user" />
  <Load from={users} rows={8}>
    {#snippet children(page)}
      <div class="mb-2 flex min-h-11 flex-wrap items-center gap-x-4 gap-y-2">
        <p class="num grow text-soft">{picking ? `${number(picked.length)} dipilih` : `${number(page.total)} user`}</p>
        {#if picking}<label class="flex min-h-11 items-center gap-2"><input type="checkbox" class="size-5" checked={allPicked} onchange={() => (picked = allPicked ? [] : pickable.map((u) => u.id))} />Semua yang tampil</label>
          <button class="btn btn-main" disabled={!picked.length || picked.length > 200} onclick={() => { what = 'plan'; plan = 'free'; days = 0; amount = undefined; reason = ''; open = true; }}>Ubah</button>{/if}
      </div>
      {#if page.list.length}
        <ul class="rows">
          {#each page.list as u (u.id)}
            {#snippet cells()}
              <span class="flex min-w-0 items-center gap-3"><Avatar name={u.name} /><span class="min-w-0"><span class="block truncate font-medium">{u.name || 'Tanpa nama'}</span><span class="block text-soft">{u.number}</span></span></span>
              <span class="max-md:text-right">{#if u.bannedUntil}<span class="tag tag-bad">diblokir</span>{:else}{u.plan}{/if}</span>
              <span class="max-md:hidden">{u.unlimited ? 'tanpa batas' : `sisa ${number(u.remaining)} dari ${number(u.limit)}`}</span>
              <span class="max-md:hidden">{number(u.credits)} kredit tetap</span>
              <span class="text-right text-soft max-md:col-start-2 max-md:row-start-2 max-md:hidden">{when(u.lastSeen) || 'belum pernah'}</span>
            {/snippet}
            <li>{#if picking}<label class="flex items-center gap-3 {u.owner ? 'text-soft' : 'cursor-pointer'}"><input type="checkbox" class="size-5 shrink-0" aria-label="Pilih {u.name || u.number}" value={u.id} disabled={u.owner} bind:group={picked} /><span class="row num grid grow grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-0 md:grid-cols-[minmax(0,2fr)_5rem_9rem_9rem_7rem]">{@render cells()}</span></label>
              {:else}<a class="row num grid grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-0 md:grid-cols-[minmax(0,2fr)_5rem_9rem_9rem_7rem]" href="/user/{u.id}">{@render cells()}</a>{/if}</li>
          {/each}
        </ul>
        {#if page.list.length < page.total}<button class="btn mt-4 w-full" disabled={busy} onclick={more} {@attach atEnd}>{busy ? 'Memuat…' : 'Muat lagi'}</button>{/if}
      {:else}<p class="note">Tidak ada user yang cocok.</p>{/if}
    {/snippet}
  </Load>
  <Sheet title="Ubah {number(picked.length)} user" label={what === 'plan' ? 'Ganti paket' : 'Tambah kredit'} done="Selesai. Hasil per user ada di atas daftar." bind:open ready={what === 'plan' || (!!amount && amount > 0 && Number.isInteger(amount) && !!reason.trim())} {run} onsaved={() => { stop(); void users.reload(); }}>
    <fieldset class="flex flex-wrap gap-x-5"><legend class="sr-only">Yang diubah</legend><label class="flex min-h-11 items-center gap-2"><input type="radio" class="size-5" bind:group={what} value="plan" />Ganti paket</label><label class="flex min-h-11 items-center gap-2"><input type="radio" class="size-5" bind:group={what} value="credit" />Tambah kredit tetap</label></fieldset>
    {#if what === 'plan'}
      <label class="flex flex-col gap-1.5">Paket<select class="field" bind:value={plan}>{#each plans as [key, label] (key)}<option value={key}>{label}</option>{/each}</select></label>
      {#if plan !== 'free'}<label class="flex flex-col gap-1.5">Berlaku<select class="field" bind:value={days}>{#each lengths as [value, label] (value)}<option {value}>{label}</option>{/each}</select></label>{/if}
    {:else}
      <label class="flex flex-col gap-1.5">Jumlah untuk tiap user<input class="field num" type="number" inputmode="numeric" min="1" step="1" bind:value={amount} required /></label>
      <label class="flex flex-col gap-1.5">Alasan<input class="field" bind:value={reason} maxlength="200" required /></label>
      {#if amount && amount > 0}<p class="num text-soft">Total {number(amount * picked.length)} kredit.</p>{/if}
    {/if}
  </Sheet>
</Page>
