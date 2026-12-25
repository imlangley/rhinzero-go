<script lang="ts">
  import { resource } from '../lib/resource.svelte.ts';
  import { brief } from '../lib/chat.ts';
  import { number, when } from '../lib/format.ts';
  import { on } from '../lib/live.svelte.ts';
  import { param } from '../lib/router.svelte.ts';
  import type { RecentChat } from '../lib/types.ts';
  import Load from '../ui/Load.svelte';
  import Avatar from '../ui/Avatar.svelte';
  import Search from '../ui/Search.svelte';
  import Tabs from '../ui/Tabs.svelte';
  import Percakapan from './Percakapan.svelte';

  let { id }: { id?: string } = $props();
  const chats = resource<RecentChat[]>(() => '/inbox', 60_000);
  let find = $state('');
  const shown = $derived((chats.data ?? []).filter((c) => (!param('jenis') || (param('jenis') === 'group') === c.group) && (c.name + ' ' + c.detail).toLowerCase().includes(find.toLowerCase())));

  // A busy group sends many events; one read a second is enough.
  $effect(() => {
    let timer = 0;
    const off = on('chat', () => { if (!timer) timer = setTimeout(() => { timer = 0; void chats.reload(); }, 1000); });
    return () => { off(); clearTimeout(timer); };
  });
</script>

<svelte:head><title>Chat · Rhinzero</title></svelte:head>

<div class="gap-4 xl:-mt-3 xl:-mb-10 xl:grid xl:h-[calc(100dvh-2.75rem)] xl:grid-cols-[22rem_minmax(0,1fr)]">
  <section class="flex min-h-0 flex-col {id ? 'max-xl:hidden' : ''}" aria-label="Daftar chat">
    <h1 class="mb-3 xl:px-1">Chat</h1>
    <div><Search label="Cari nama" value={find} onsearch={(t) => (find = t)} /></div>
    <div class="mt-3 *:mb-3"><Tabs label="Jenis chat" name="jenis" tabs={[['', 'Semua'], ['private', 'Pribadi'], ['group', 'Grup']]} /></div>
    <Load from={chats} rows={8}>
      {#snippet children()}
        {#if shown.length}
          <ul class="num min-h-0 rounded-lg bg-raised p-1.5 xl:overflow-y-auto">{#each shown as c (c.id)}
            <li><a class="flex items-center gap-3 rounded-[1.125rem] px-2.5 py-2.5 text-ink no-underline {c.id === id ? 'bg-tint' : 'hover:bg-fill'}" href="/chat/{c.id}{param('jenis') ? `?jenis=${param('jenis')}` : ''}" aria-current={c.id === id ? 'page' : undefined}>
              <Avatar name={c.name} group={c.group} size={48} />
              <span class="min-w-0 grow"><span class="flex items-baseline gap-2"><span class="min-w-0 grow truncate font-semibold">{c.name || c.detail || 'Tanpa nama'}</span><time class="shrink-0 text-[0.8125rem] text-soft">{when(c.at)}</time></span>
                <span class="flex items-center gap-2"><span class="min-w-0 grow truncate text-soft">{c.last.mine ? 'Bot: ' : c.group ? `${c.last.from}: ` : ''}{brief(c.last)}</span>{#if c.unread && c.id !== id}<span class="min-w-5.5 rounded-full bg-accent px-1.5 text-center text-xs leading-5.5 font-semibold text-onaccent" aria-label="{number(c.unread)} pesan baru">{number(c.unread)}</span>{/if}</span></span></a></li>{/each}</ul>
        {:else if chats.data?.length}<p class="note">Tidak ada chat yang cocok.</p>
        {:else}<p class="note">Belum ada pesan sejak bot menyala. Untuk memulai chat, buka user atau grup lalu tekan Kirim pesan.</p>{/if}
        <p class="px-3 pt-3 text-[0.8125rem] text-soft">Pesan sejak bot menyala, hanya di memori dan tidak disimpan.</p>
      {/snippet}
    </Load>
  </section>
  {#if id}{#key id}<Percakapan {id} />{/key}{:else}<div class="hidden items-center justify-center rounded-lg bg-raised xl:flex"><p class="max-w-64 text-center text-soft">Pilih chat di kiri untuk membaca dan membalas.</p></div>{/if}
</div>
