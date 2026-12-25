<script lang="ts">
  import { tick } from 'svelte';
  import { keepKey, say } from '../lib/actions.svelte.ts';
  import { get, newKey, query, send } from '../lib/api.ts';
  import { brief, kinds } from '../lib/chat.ts';
  import { clockOf, dayName } from '../lib/format.ts';
  import { on } from '../lib/live.svelte.ts';
  import { resource } from '../lib/resource.svelte.ts';
  import { go, param } from '../lib/router.svelte.ts';
  import type { ChatLine, Conversation } from '../lib/types.ts';
  import Avatar from '../ui/Avatar.svelte';
  import FileButton from '../ui/FileButton.svelte';
  import Icon from '../ui/Icon.svelte';
  import Load from '../ui/Load.svelte';
  import ChatFile from './ChatFile.svelte';
  import InfoChat from './InfoChat.svelte';

  // One chat: what was said lately, and a box to answer as the bot.
  let { id }: { id: string } = $props();
  // A search result opens the chat as it was at that message.
  const upTo = Number(param('sampai')) || 0;
  const chat = resource<Conversation>(() => `/inbox/${id}` + query({ before: upTo ? upTo + 1 || 1 : undefined }));
  let older = $state.raw<ChatLine[]>([]);
  let more = $state(true);
  let fetching = $state(false);
  let pane = $state<HTMLElement>();
  // Pages already read stay while the newest one moves on.
  let seen: ChatLine[] = [];
  const lines = $derived.by(() => {
    if (chat.data && !chat.data.messages.length) seen = [];
    const all = new Map([...older, ...seen, ...(chat.data?.messages ?? [])].map((m) => [m.seq, m]));
    return (seen = chat.data?.messages.length ? [...all.values()].sort((a, b) => a.seq - b.seq) : []);
  });
  $effect(() => { if (chat.data && !chat.data.messages.length) older = []; }); // the history was deleted
  async function earlier() {
    const first = lines[0];
    if (fetching || !first || !more || (!older.length && !chat.data?.more)) return;
    fetching = true;
    try {
      const page = await get<Conversation>(`/inbox/${id}` + query({ before: first.seq }));
      const height = pane?.scrollHeight ?? 0;
      more = page.more;
      older = [...page.messages, ...older];
      await tick();
      if (pane) pane.scrollTop += pane.scrollHeight - height;
    } catch (err) {
      error = say(err);
    }
    fetching = false;
  }
  /** Asks the main phone, then looks for its answer a few times. */
  async function askPhone() {
    asking = true;
    error = '';
    try {
      await send('POST', `/inbox/${id}/older`, undefined, { key: newKey() });
      const first = lines[0]?.seq;
      for (let i = 0; i < 10 && gone.signal.aborted === false; i++) {
        await new Promise((r) => setTimeout(r, 2000));
        const page = await get<Conversation>(`/inbox/${id}` + query({ before: first }), gone.signal);
        if (!page.messages.length) continue;
        more = page.more;
        older = [...page.messages, ...older];
        asking = false;
        return;
      }
      error = 'Belum ada pesan lama yang masuk. HP utama bot mungkin offline atau tidak mengirim pesan lama. Pesan yang melewati lama simpan tidak ikut diambil.';
    } catch (err) {
      if (!gone.signal.aborted) error = say(err);
    }
    asking = false;
  }
  const gone = new AbortController();
  $effect(() => () => gone.abort());
  let asking = $state(false);
  let text = $state('');
  let quote = $state.raw<ChatLine | null>(null);
  let file = $state.raw<{ blob: Blob; name: string } | null>(null);
  let sending = $state(false);
  let error = $state('');
  let key = newKey();
  let info = $state(false);
  let box = $state<HTMLTextAreaElement>();

  $effect(() => {
    let timer = 0;
    const off = on('chat', (e) => { if (e.id === id && !timer) timer = setTimeout(() => { timer = 0; void chat.reload(); }, 300); });
    return () => { off(); clearTimeout(timer); };
  });
  /** Stays at the newest message, unless the reader scrolled up. */
  function follow(node: HTMLElement) {
    let end = true;
    pane = node;
    const moved = () => { end = node.scrollHeight - node.scrollTop - node.clientHeight < 80; if (node.scrollTop < 200 && node.scrollHeight > node.clientHeight) void earlier(); };
    node.addEventListener('scroll', moved, { passive: true });
    $effect(() => { if (chat.data && end) node.scrollTop = node.scrollHeight; });
    return () => node.removeEventListener('scroll', moved);
  }

  async function submit(e?: Event) {
    e?.preventDefault();
    if (sending || (!text.trim() && !file)) return;
    sending = true;
    error = '';
    const form = new FormData();
    form.set('text', text);
    if (quote) form.set('quote', quote.id);
    if (file) form.set('file', file.blob, file.name);
    try {
      await send('POST', `/inbox/${id}`, form, { key });
      text = '';
      quote = file = null;
      key = newKey();
      if (upTo) go(`/chat/${id}`);
      else void chat.reload();
    } catch (err) {
      error = say(err);
      if (!keepKey(err)) key = newKey();
    }
    sending = false;
    box?.focus();
  }
  // Enter sends where there is a keyboard; on a phone it starts a new line.
  function typed(e: KeyboardEvent) {
    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing && matchMedia('(pointer: fine)').matches) void submit(e);
  }
  function reply(m: ChatLine) {
    quote = m;
    box?.focus();
  }
  const day = (m?: ChatLine) => (m ? dayName(m.at) : '');
  /** One person's messages in a row read as one block. */
  const joined = (a?: ChatLine, b?: ChatLine) => !!a && !!b && a.mine === b.mine && a.from === b.from && day(a) === day(b);
</script>

<!-- On a phone the chat takes the whole screen, as in WhatsApp. -->
<section class="num flex min-h-0 min-w-0 bg-raised max-lg:fixed max-lg:inset-0 max-lg:z-20 max-lg:pt-[env(safe-area-inset-top)] max-lg:pb-[env(safe-area-inset-bottom)] lg:overflow-clip lg:rounded-lg lg:max-xl:h-[calc(100dvh-6rem)]" aria-label="Percakapan">
  <div class="flex min-w-0 grow flex-col {info ? 'max-xl:hidden' : ''}">
    <header class="flex items-center gap-3 px-3 py-2.5">
      <a class="btn btn-quiet btn-icon -mr-2 -ml-1 xl:hidden" href="/chat{param('jenis') ? `?jenis=${param('jenis')}` : ''}" aria-label="Kembali"><Icon name="back" /></a>
      {#if chat.data}<Avatar name={chat.data.name} group={chat.data.group} size={42} />{/if}
      <div class="min-w-0 grow"><h2 class="truncate">{chat.data?.name || chat.data?.detail || 'Chat'}</h2>
        {#if chat.data}<p class="truncate text-[0.8125rem] text-soft">{chat.data.group ? 'Grup' : chat.data.detail}</p>{/if}</div>
      {#if chat.data}<button class="btn btn-quiet btn-icon {info ? 'bg-tint' : ''}" aria-label="Info" aria-expanded={info} onclick={() => (info = !info)}><Icon name="info" size={22} /></button>{/if}
    </header>
    <div class="min-h-0 grow overflow-y-auto overscroll-contain bg-paper px-3 py-4 sm:px-5 lg:mx-1.5 lg:rounded-md" {@attach follow}>
      <Load from={chat} rows={6}>
        {#snippet children(c)}
          {#if lines.length}
            {#if more && (c.more || older.length)}<p class="mb-2 text-center"><button class="btn btn-quiet" disabled={fetching} onclick={earlier}>{fetching ? 'Memuat…' : 'Muat pesan lama'}</button></p>
            {:else}<p class="mb-2 text-center"><button class="btn btn-quiet" disabled={asking} onclick={askPhone}>{asking ? 'Menunggu HP utama…' : 'Minta pesan lama ke HP utama'}</button></p>{/if}
            <ol class="flex flex-col">{#each lines as m, i (m.id)}
              {#if day(m) !== day(lines[i - 1])}<li class="my-3 self-center rounded-full bg-raised px-3 py-1 text-[0.8125rem] font-medium text-soft">{day(m)}</li>{/if}
              <li class="group flex max-w-[min(38rem,90%)] items-center gap-1 {m.mine ? 'flex-row-reverse self-end' : 'self-start'} {joined(lines[i - 1], m) ? 'mt-1' : 'mt-3'}">
                <div class="min-w-0 rounded-[1.25rem] px-3.5 py-2 {m.mine ? 'bg-tint' : 'bg-raised'} {m.seq === upTo ? 'outline-2 outline-accent' : ''} {joined(m, lines[i + 1]) ? '' : m.mine ? 'rounded-br-md' : 'rounded-bl-md'}">
                  {#if c.group && !m.mine && !joined(lines[i - 1], m)}<p class="truncate text-[0.8125rem] font-semibold text-accent">{m.from}</p>{/if}
                  {#if m.quote}{@render quoted(m.reply)}{/if}
                  {#if m.media}<ChatFile {id} {m} />{:else if kinds[m.kind]}<p class="text-soft {m.text ? '' : 'inline'}">{kinds[m.kind]}</p>{/if}
                  {#if m.text}<span class="whitespace-pre-wrap wrap-anywhere">{m.text}</span>{/if}
                  <time class="float-right mt-1.5 ml-3 text-[0.6875rem] leading-none text-soft">{clockOf(m.at)}</time>
                </div>
                <button class="flex size-11 shrink-0 items-center justify-center rounded-full text-soft hover:bg-fill hover:text-ink focus-visible:opacity-100 pointer-fine:opacity-0 pointer-fine:group-hover:opacity-100" aria-label="Balas {m.from}: {brief(m)}" onclick={() => reply(m)}><Icon name="reply" size={18} /></button></li>{/each}</ol>
          {:else}<p class="mx-auto max-w-72 pt-10 text-center text-soft">Belum ada pesan. Pesan pertama bisa dikirim dari sini.</p>{/if}
        {/snippet}
      </Load>
    </div>
    {#if upTo}<a class="btn mx-2.5 mt-2.5" href="/chat/{id}">Ke pesan terbaru</a>{/if}
    <form class="flex flex-col gap-2 p-2.5" onsubmit={submit}>
      {#if quote}{@render attached(`Membalas ${quote.from}: ${brief(quote)}`, 'Batal membalas', () => (quote = null))}{/if}
      {#if file}{@render attached(file.name, 'Lepas file', () => (file = null))}{/if}
      {#if error}<p class="px-2 text-bad" role="alert">{error}</p>{/if}
      <div class="flex gap-2"><FileButton label="Gambar atau video" icon="clip" accept="image/png,image/jpeg,video/mp4" disabled={sending} onfile={(form, name) => (file = { blob: form.get('file') as File, name })} />
        <textarea bind:this={box} bind:value={text} class="field bg-fill max-h-40 min-h-11 min-w-0 grow resize-none rounded-[1.375rem] px-4 leading-normal field-sizing-content" rows="1" maxlength="4096" placeholder="Tulis sebagai bot" aria-label="Pesan" onkeydown={typed}></textarea>
        <button class="btn btn-main btn-icon shrink-0 self-end" aria-label={sending ? 'Mengirim' : 'Kirim'} disabled={sending || (!text.trim() && !file)}><Icon name={sending ? 'wait' : 'send'} /></button></div>
    </form>
  </div>
  {#if info && chat.data}<InfoChat {id} name={chat.data.name || chat.data.detail} group={chat.data.group} onclose={() => (info = false)} />{/if}
</section>

{#snippet quoted(m?: ChatLine)}
  <p class="mb-1.5 rounded-xl bg-fill px-2.5 py-1.5 text-[0.8125rem]">{#if m}<b class="block truncate font-semibold">{m.from}</b><span class="line-clamp-2 text-soft wrap-anywhere">{brief(m)}</span>{:else}<span class="text-soft">Membalas pesan lama</span>{/if}</p>
{/snippet}
{#snippet attached(label: string, off: string, drop: () => void)}
  <p class="flex items-center gap-2 rounded-md bg-fill pl-4"><span class="min-w-0 grow truncate">{label}</span><button type="button" class="btn btn-quiet btn-icon" aria-label={off} onclick={drop}><Icon name="close" size={18} /></button></p>
{/snippet}
