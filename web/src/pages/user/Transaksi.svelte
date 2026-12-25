<script lang="ts">
  import { say, toast } from '../../lib/actions.svelte.ts';
  import { get, query } from '../../lib/api.ts';
  import { number, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { Transaction } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';

  let { user = '', status = '' }: { user?: string; status?: string } = $props();
  const size = 50;
  const path = (before?: number) => '/transactions' + query({ user, status, before });
  const list = resource<Transaction[]>(() => path());
  let done = $state(false);
  let busy = $state(false);
  $effect(() => { void path(); done = false; });

  async function more() {
    busy = true;
    try {
      const next = await get<Transaction[]>(path(list.data?.at(-1)?.cursor));
      list.set([...(list.data ?? []), ...next]);
      done = next.length < size;
    } catch (err) {
      toast(say(err), { bad: true });
    }
    busy = false;
  }
  const statuses = { reserved: 'dipesan', committed: 'selesai', refunded: 'dikembalikan', expired: 'kedaluwarsa' };
  const names: Record<string, string> = { addcredit: 'Kredit ditambah', deductcredit: 'Kredit dikurangi' };
</script>

<Load from={list}>
  {#snippet children(all)}
    {#if all.length}
      <ol class="rows num">
        {#each all as t (t.cursor)}
          <li class="grid grid-cols-[minmax(0,1fr)_auto] gap-x-4 py-2.5">
            <span class="truncate font-medium">{names[t.command] ?? t.command}</span><span class="text-right {t.command === 'addcredit' ? 'text-good' : ''}">{t.command === 'addcredit' ? '+' : t.status === 'committed' ? '−' : ''}{number(t.cost)}</span>
            <span class="min-w-0 truncate text-soft">{when(t.at)}{#if !user}{' · '}<a class="text-accent underline" href="/user/{t.userId}">{t.name || t.number}</a>{/if}{#if t.reason && names[t.command]} · {t.reason.replace(/^manual_(topup|deduct)(: )?/, '')}{/if}</span><span class="text-right text-soft">{statuses[t.status]}</span>
          </li>
        {/each}
      </ol>
      {#if all.length >= size && !done}<button class="btn mt-4 w-full" disabled={busy} onclick={more}>{busy ? 'Memuat…' : 'Muat yang lebih lama'}</button>{/if}
    {:else}<p class="note">Belum ada transaksi.</p>{/if}
  {/snippet}
</Load>
