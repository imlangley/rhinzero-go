<script lang="ts">
  import { when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  let { id }: { id: string } = $props();
  const reminders = resource<{ id: string; text: string; due: number; status: string; chat: string; repeat: boolean }[]>(() => `/users/${id}/reminders`);
  const status: Record<string, [string, string]> = { pending: ['menunggu', ''], sending: ['dikirim', ''], sent: ['terkirim', 'tag-good'], failed: ['gagal', 'tag-bad'], cancelled: ['dibatalkan', ''], done: ['selesai', 'tag-good'] };
</script>

<Page title="Pengingat" back="/user/{id}">
  <Load from={reminders}>
    {#snippet children(list)}
      {#if list.length}<ul class="rows">{#each list as r (r.id)}<li class="flex flex-col gap-1 py-2.5"><span class="whitespace-pre-wrap wrap-anywhere">{r.text}</span><span class="num flex flex-wrap items-center gap-x-2 text-soft"><span class="tag {status[r.status]?.[1] ?? ''}">{status[r.status]?.[0] ?? r.status}</span>{when(r.due)} · {r.chat}{r.repeat ? ' · berulang' : ''}</span></li>{/each}</ul>
      {:else}<p class="note">Belum ada pengingat.</p>{/if}
    {/snippet}
  </Load>
</Page>
