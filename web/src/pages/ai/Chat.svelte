<script lang="ts">
  import { act, say, toast } from '../../lib/actions.svelte.ts';
  import { get, query, send } from '../../lib/api.ts';
  import { number, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param } from '../../lib/router.svelte.ts';
  import { near } from '../../lib/seen.ts';
  import type { AiChat } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Pick from '../../ui/Pick.svelte';

  type Chats = { list: AiChat[]; total: number };
  const path = (offset = 0) => '/ai/chats' + query({ kind: param('jenis'), offset: offset || undefined });
  let busy = $state(false);
  const chats = resource<Chats>(() => path());

  async function reset(c: AiChat) {
    if (await act({ title: `Reset ingatan AI di ${c.name || c.detail}?`, detail: `${number(c.messages)} pesan yang diingat AI dihapus dan tidak bisa dikembalikan.`, label: 'Reset ingatan', danger: true, done: 'Ingatan direset.', run: (o) => send('DELETE', `/ai/chats/${c.id}`, undefined, o) })) await chats.reload();
  }
  async function more() {
    const now = chats.data;
    if (!now || busy) return;
    busy = true;
    try {
      const next = await get<Chats>(path(now.list.length));
      const known = new Set(now.list.map((c) => c.id));
      chats.set({ total: next.total, list: [...now.list, ...next.list.filter((c) => !known.has(c.id))] });
    } catch (err) {
      toast(say(err), { bad: true });
    }
    busy = false;
  }
  const atEnd = near(more);
</script>

<Page title="Ingatan AI per chat" back="/ai" lead="Ukurannya saja. Membuka isinya dicatat di Catatan perubahan.">
  <div class="mb-3 flex"><Pick label="Jenis chat" name="jenis" options={[['', 'Chat pribadi'], ['group', 'Grup']]} /></div>
  <Load from={chats} rows={8}>
    {#snippet children(page)}
      <p class="num mb-2 text-soft">{number(page.total)} chat</p>
      {#if page.list.length}
        <ul class="rows num">{#each page.list as c (c.id)}
          <li class="row flex-wrap gap-y-1"><a class="min-w-0 grow basis-56 text-ink no-underline hover:underline" href="/ai/chat/{c.id}"><span class="block truncate font-medium">{c.name || 'Tanpa nama'}</span><span class="block text-soft">{number(c.messages)} pesan, kira-kira {number(c.tokens)} token{c.summarised ? ', sudah diringkas' : ''}</span></a>
            <span class="text-soft">{when(c.lastAt)}</span><button class="btn" onclick={() => reset(c)}>Reset</button></li>{/each}</ul>
        {#if page.list.length < page.total}<button class="btn mt-4 w-full" disabled={busy} onclick={more} {@attach atEnd}>{busy ? 'Memuat…' : 'Muat lagi'}</button>{/if}
      {:else}<p class="note">AI belum punya ingatan obrolan di sini.</p>{/if}
    {/snippet}
  </Load>
</Page>
