<script lang="ts">
  import { get, query } from '../../lib/api.ts';
  import { say, toast } from '../../lib/actions.svelte.ts';
  import { number, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param } from '../../lib/router.svelte.ts';
  import type { User } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Pick from '../../ui/Pick.svelte';
  import Search from '../../ui/Search.svelte';

  type Users = { list: User[]; total: number };
  let text = $state('');
  let busy = $state(false);
  const path = (offset = 0) => '/users' + query({ q: text, plan: param('paket'), show: param('tampil'), sort: param('urut'), offset: offset || undefined });
  const users = resource<Users>(() => path());

  async function more() {
    const now = users.data;
    if (!now) return;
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
</script>

<Page title="User" wide>
  {#snippet tools()}<a class="btn" href="/user/kredit">Riwayat kredit</a>{/snippet}
  <div class="mb-4 flex flex-col gap-2 lg:flex-row">
    <Search label="Cari nama atau nomor" value={text} onsearch={(t) => (text = t)} />
    <div class="flex gap-2">
      <Pick label="Paket" name="paket" options={[['', 'Semua paket'], ['free', 'Free'], ['lite', 'Lite'], ['plus', 'Plus'], ['pro', 'Pro'], ['vip', 'VIP']]} />
      <Pick label="Tampilkan" name="tampil" options={[['', 'Semua user'], ['banned', 'Diblokir'], ['idle', 'Diam 30 hari']]} />
      <Pick label="Urutkan" name="urut" options={[['', 'Terakhir aktif'], ['credits', 'Kredit tetap'], ['xp', 'XP'], ['name', 'Nama']]} />
    </div>
  </div>
  <Load from={users} rows={8}>
    {#snippet children(page)}
      <p class="num mb-2 text-soft">{number(page.total)} user</p>
      {#if page.list.length}
        <ul class="rows">
          {#each page.list as u (u.id)}
            <li><a class="row num grid grid-cols-[minmax(0,1fr)_auto] gap-x-4 gap-y-0 md:grid-cols-[minmax(0,2fr)_5rem_9rem_9rem_7rem]" href="/user/{u.id}">
              <span class="min-w-0"><span class="block truncate font-medium">{u.name || 'Tanpa nama'}</span><span class="block text-soft">{u.number}</span></span>
              <span class="max-md:text-right">{#if u.bannedUntil}<span class="tag tag-bad">diblokir</span>{:else}{u.plan}{/if}</span>
              <span class="max-md:hidden">{u.unlimited ? 'tanpa batas' : `sisa ${number(u.remaining)} dari ${number(u.limit)}`}</span>
              <span class="max-md:hidden">{number(u.credits)} kredit tetap</span>
              <span class="text-right text-soft max-md:col-start-2 max-md:row-start-2 max-md:hidden">{when(u.lastSeen) || 'belum pernah'}</span>
            </a></li>
          {/each}
        </ul>
        {#if page.list.length < page.total}<button class="btn mt-4 w-full" disabled={busy} onclick={more}>{busy ? 'Memuat…' : 'Muat lagi'}</button>{/if}
      {:else}<p class="note">Tidak ada user yang cocok.</p>{/if}
    {/snippet}
  </Load>
</Page>
