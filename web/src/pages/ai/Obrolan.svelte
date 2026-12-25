<script lang="ts">
  import { when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  let { id }: { id: string } = $props();
  type Chat = { name: string; summary: string; messages: { id: number; role: string; from?: string; text: string; at: number }[] };
  const chat = resource<Chat>(() => `/chats/${id}/messages`);
</script>

<Page title="Obrolan dengan AI" lead={chat.data?.name}>
  <Load from={chat}>
    {#snippet children(c)}
      {#if c.summary}<details class="mb-6"><summary class="min-h-11 py-2.5 font-medium text-accent">Ringkasan obrolan lama</summary><p class="note max-w-[70ch] whitespace-pre-wrap wrap-anywhere">{c.summary}</p></details>{/if}
      {#if c.messages.length}
        <ol class="rows">{#each c.messages as m (m.id)}<li class="py-3"><p class="num flex justify-between text-soft"><b class="font-medium {m.role === 'assistant' ? 'text-accent' : 'text-ink'}">{m.role === 'assistant' ? 'Bot' : (m.from ?? 'User')}</b><time>{when(m.at)}</time></p><p class="mt-0.5 max-w-[70ch] whitespace-pre-wrap wrap-anywhere">{m.text}</p></li>{/each}</ol>
      {:else}<p class="note">Belum ada obrolan yang tersimpan.</p>{/if}
    {/snippet}
  </Load>
</Page>
