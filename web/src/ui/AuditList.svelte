<script lang="ts">
  import { actionName, originName } from '../lib/audit.ts';
  import { when } from '../lib/format.ts';
  import type { AuditEntry } from '../lib/types.ts';
  import { stateName } from '../lib/whatsapp.ts';

  let { list }: { list: AuditEntry[] } = $props();
</script>

<ol class="rows">
  {#each list as e (e.id)}
    <li class="flex flex-col gap-0.5 py-2.5">
      <span class="flex flex-wrap items-baseline gap-x-2"><b class="font-medium">{actionName(e.action)}</b>{#if e.target}{#if e.link && e.targetId}<a class="num text-accent wrap-anywhere" href="/{e.link}/{e.targetId}">{e.target}</a>{:else}<span class="num text-soft wrap-anywhere">{e.target}</span>{/if}{/if}
        {#if e.result === 'failed'}<span class="tag tag-bad">gagal</span>{:else if e.result === 'unknown'}<span class="tag tag-warn">hasil tidak pasti</span>{/if}
        <time class="num ml-auto text-soft">{when(e.at)}</time></span>
      {#each e.changes ?? [] as line, i (i)}<span class="wrap-anywhere">{line}</span>{/each}
      {#if e.action === 'whatsapp.state'}<span>{stateName(e.after ?? '')}</span>
      {:else if e.action === 'bot.start'}{#if e.before}<span>Sebelumnya mati mendadak</span>{/if}
      {:else if e.before || e.after}<span class="wrap-anywhere">{#if e.before}<span class="text-soft">{e.before} menjadi</span>{' '}{/if}{e.after || 'kosong'}</span>{/if}
      <span class="text-[0.8125rem] text-soft">dari {originName(e.origin)}</span>
    </li>
  {/each}
</ol>
