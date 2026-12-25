<script lang="ts">
  import { actionName, originName } from '../lib/audit.ts';
  import { when } from '../lib/format.ts';
  import type { AuditEntry } from '../lib/types.ts';

  let { list }: { list: AuditEntry[] } = $props();
</script>

<ol class="rows">
  {#each list as e (e.id)}
    <li class="flex flex-col gap-0.5 py-2.5">
      <span class="flex flex-wrap items-baseline gap-x-2"><b class="font-medium">{actionName(e.action)}</b>{#if e.target}<span class="num text-soft wrap-anywhere">{e.target}</span>{/if}
        {#if e.result === 'failed'}<span class="tag tag-bad">gagal</span>{:else if e.result === 'unknown'}<span class="tag tag-warn">hasil tidak pasti</span>{/if}
        <time class="num ml-auto text-soft">{when(e.at)}</time></span>
      {#if e.before || e.after}<span class="wrap-anywhere">{#if e.before}<span class="text-soft">{e.before} menjadi</span>{' '}{/if}{e.after || 'kosong'}</span>{/if}
      <span class="text-[0.8125rem] text-soft">dari {originName(e.origin)}</span>
    </li>
  {/each}
</ol>
