<script lang="ts">
  import { bytes, span, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { About } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  const about = resource<About>(() => '/about', 30_000);
  const facts = (a: About): [string, string][] => [
    ['Versi', a.version], ['Commit', a.commit], ['Go', a.go],
    ['Menyala sejak', `${when(a.started)} (${span(Date.now() - a.started)})`],
    ['Skema database', `versi ${a.schema}`],
    ['RAM bot', a.memory ? `${bytes(a.memory)}${a.memoryHigh ? ` dari batas ${bytes(a.memoryHigh)}` : ''}` : `${bytes(a.heap)} dipakai program`],
    ['Disk', a.diskTotal ? `${bytes(a.diskFree)} kosong dari ${bytes(a.diskTotal)}` : 'tidak terbaca di server ini'],
    ['RhinAI', a.rhinai ? 'terpasang' : 'belum diatur'], ['RhinAPI', a.rhinapi ? 'terpasang' : 'belum diatur'],
  ];
</script>

<Page title="Tentang" back="/sistem">
  <Load from={about} rows={9}>
    {#snippet children(a)}
      <dl class="rows">
        {#each facts(a) as [name, value] (name)}<div class="flex flex-wrap justify-between gap-x-6 py-2.5"><dt class="text-soft">{name}</dt><dd class="num wrap-anywhere">{value}</dd></div>{/each}
      </dl>
      <h2 class="mt-8 mb-2">Pemeriksaan awal</h2>
      <ul class="rows">
        {#each a.checks as c (c.name)}<li class="row"><span class="grow">{c.name}{#if c.status !== 'pass' && c.message}<span class="block text-soft">{c.message}</span>{/if}</span><span class="tag {c.status === 'pass' ? 'tag-good' : c.status === 'warn' ? 'tag-warn' : 'tag-bad'}">{c.status === 'pass' ? 'aman' : c.status === 'warn' ? 'perlu dilihat' : 'gagal'}</span></li>{/each}
      </ul>
    {/snippet}
  </Load>
</Page>
