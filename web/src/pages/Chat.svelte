<script lang="ts">
  import { resource } from '../lib/resource.svelte.ts';
  import { brief } from '../lib/chat.ts';
  import { query } from '../lib/api.ts';
  import { number, when } from '../lib/format.ts';
  import { on } from '../lib/live.svelte.ts';
  import { param } from '../lib/router.svelte.ts';
  import type { Inbox, RecentChat } from '../lib/types.ts';
  import Load from '../ui/Load.svelte';
  import Avatar from '../ui/Avatar.svelte';
  import Search from '../ui/Search.svelte';
  import Tabs from '../ui/Tabs.svelte';
  import Percakapan from './Percakapan.svelte';

  let { id }: { id?: string } = $props();
  let limit = $state(200);
  let find = $state('');
  const chats = resource<Inbox>(() => '/inbox' + query({ limit }), 60_000);
  const hits = resource<Inbox>(() => (find.length < 2 ? null : '/inbox' + query({ text: find })));
  const shown = $derived((chats.data?.list ?? []).filter((c) => (!param('jenis') || (param('jenis') === 'group') === c.group) && (c.name + ' ' + c.detail).toLowerCase().includes(find.toLowerCase())));

  // A busy group sends many events; one read a second is enough.
  $effect(() => {
    let timer = 0;
    const off = on('chat', () => { if (!timer) timer = setTimeout(() => { timer = 0; void chats.reload(); }, 1000); });
    return () => { off(); clearTimeout(timer); };
  });
  const place = (c: RecentChat, seq = 0) => `/chat/${c.id}` + query({ jenis: param('jenis'), sampai: seq || undefined });
</script>

{#snippet row(c: RecentChat, seq = 0)}
  <li><a class="flex items-center gap-3 rounded-[1.125rem] px-2.5 py-2.5 text-ink no-underline {c.id === id && !seq ? 'bg-tint' : 'hover:bg-fill'}" href={place(c, seq)} aria-current={c.id === id && !seq ? 'page' : undefined}>
    <Avatar name={c.name} group={c.group} size={seq ? 40 : 48} />
    <span class="min-w-0 grow"><span class="flex items-baseline gap-2"><span class="min-w-0 grow truncate font-semibold">{c.name || c.detail || 'Tanpa nama'}</span><time class="shrink-0 text-[0.8125rem] text-soft">{when(c.at)}</time></span>
      <span class="flex items-center gap-2"><span class="min-w-0 grow truncate text-soft">{c.last.mine ? 'Bot: ' : c.group ? `${c.last.from}: ` : ''}{brief(c.last)}</span>{#if c.unread && c.id !== id}<span class="min-w-5.5 rounded-full bg-accent px-1.5 text-center text-xs leading-5.5 font-semibold text-onaccent" aria-label="{number(c.unread)} pesan baru">{number(c.unread)}</span>{/if}</span></span></a></li>
{/snippet}

<svelte:head><title>Chat · Rhinzero</title></svelte:head>

<div class="gap-4 xl:-mt-3 xl:-mb-10 xl:grid xl:h-[calc(100dvh-2.75rem)] xl:grid-cols-[22rem_minmax(0,1fr)]">
  <section class="flex min-h-0 flex-col {id ? 'max-xl:hidden' : ''}" aria-label="Daftar chat">
    <h1 class="mb-3 xl:px-1">Chat</h1>
    <div><Search label="Cari nama atau isi pesan" value={find} onsearch={(t) => (find = t)} /></div>
    <div class="mt-3 *:mb-3"><Tabs label="Jenis chat" name="jenis" tabs={[['', 'Semua'], ['private', 'Pribadi'], ['group', 'Grup']]} /></div>
    <Load from={chats} rows={8}>
      {#snippet children(d)}
        <div class="min-h-0 rounded-lg bg-raised p-1.5 empty:hidden xl:overflow-y-auto">
          {#if shown.length}<ul class="num">{#each shown as c (c.id)}{@render row(c)}{/each}</ul>
            {#if d.more && !find}<button class="btn btn-quiet w-full" onclick={() => (limit += 200)}>Muat chat lain</button>{/if}
          {:else if !d.list.length}<p class="px-3 py-3 text-soft">Belum ada pesan. Untuk memulai chat, buka user atau grup lalu tekan Kirim pesan.</p>
          {:else if find.length < 2}<p class="px-3 py-3 text-soft">Tidak ada chat yang cocok.</p>{/if}
          {#if find.length >= 2}<h2 class="px-3 pt-3 pb-1">Isi pesan</h2>
            {#if hits.data?.list.length}<ul class="num">{#each hits.data.list as c (c.last.seq)}{@render row(c, c.last.seq)}{/each}</ul>
              {#if hits.data.more}<p class="px-3 pt-1 pb-2 text-[0.8125rem] text-soft">Hanya 50 yang terbaru. Tambah kata untuk mempersempit.</p>{/if}
            {:else}<p class="px-3 pb-3 text-soft">{hits.error ? hits.error.message : hits.data ? 'Tidak ada pesan yang cocok.' : 'Mencari…'}</p>{/if}{/if}
        </div>
        <p class="px-3 pt-3 text-[0.8125rem] text-soft">{d.days ? `Disimpan ${number(d.days)} hari` : 'Disimpan selamanya'} di server. <a class="text-accent underline" href="/sistem/setelan">Atur</a></p>
      {/snippet}
    </Load>
  </section>
  {#if id}{#key id + param('sampai')}<Percakapan {id} />{/key}{:else}<div class="hidden items-center justify-center rounded-lg bg-raised xl:flex"><p class="max-w-64 text-center text-soft">Pilih chat di kiri untuk membaca dan membalas.</p></div>{/if}
</div>
