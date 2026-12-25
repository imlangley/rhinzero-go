<script lang="ts">
  import { kinds } from '../lib/chat.ts';
  import type { ChatLine } from '../lib/types.ts';
  import Icon from '../ui/Icon.svelte';

  // A file is fetched from WhatsApp only when it is opened.
  let { id, m }: { id: string; m: ChatLine } = $props();
  const url = $derived(`/api/v1/inbox/${id}/media/${encodeURIComponent(m.id)}`);
  const name = $derived(kinds[m.kind] ?? 'File');
  let open = $state(false);
  let failed = $state(false);
</script>

{#if failed}<p class="text-soft">{name} tidak bisa dibuka, mungkin sudah dihapus dari WhatsApp. <button class="min-h-11 font-semibold text-accent" onclick={() => (failed = false)}>Coba lagi</button></p>
{:else if m.kind === 'document'}<a class="btn my-1" href={url} download={m.text || 'dokumen'} target="_self"><Icon name="save" size={18} />Unduh dokumen</a>
{:else if !open}<button class="btn my-1" onclick={() => (open = true)}><Icon name="play" size={18} />Buka {name.toLowerCase()}</button>
{:else if m.kind === 'image' || m.kind === 'sticker'}<img class="my-1 max-h-96 max-w-full rounded-md object-contain {m.kind === 'sticker' ? 'size-40' : ''}" src={url} alt="{name} dari {m.from}" onerror={() => (failed = true)} />
{:else if m.kind === 'audio' || m.kind === 'voice'}<audio class="my-1 w-64 max-w-full" src={url} controls onerror={() => (failed = true)}></audio>
{:else}<!-- svelte-ignore a11y_media_has_caption --><video class="my-1 max-h-96 max-w-full rounded-md" src={url} controls onerror={() => (failed = true)}></video>{/if}
