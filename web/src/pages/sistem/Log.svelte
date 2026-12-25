<script lang="ts">
  import { query } from '../../lib/api.ts';
  import { live, on } from '../../lib/live.svelte.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param, setParam } from '../../lib/router.svelte.ts';
  import type { LogLine } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Search from '../../ui/Search.svelte';

  const ranks = ['DEBUG', 'INFO', 'WARN', 'ERROR'];
  const shown = 500;
  const logs = resource<LogLine[]>(() => '/logs' + query({ level: param('level'), q: param('q'), limit: shown }));
  let paused = $state(false);

  $effect(() => on('log', (line) => {
    if (paused || !logs.data) return;
    if (ranks.indexOf(line.level) < ranks.indexOf(param('level'))) return;
    const word = param('q').toLowerCase();
    if (word && !`${line.msg} ${line.attrs ?? ''}`.toLowerCase().includes(word)) return;
    logs.set([line, ...logs.data].slice(0, shown));
  }));
  // Lines that passed while the tab was hidden are read again.
  $effect(() => {
    const seen = () => { if (!document.hidden && !paused) void logs.reload(); };
    document.addEventListener('visibilitychange', seen);
    return () => document.removeEventListener('visibilitychange', seen);
  });
  const color: Record<string, string> = { WARN: 'text-warn', ERROR: 'text-bad' };
  const clock = (iso: string) => new Date(iso).toLocaleTimeString('id-ID', { timeZone: 'Asia/Jakarta' });
</script>

<Page title="Log" back="/sistem" wide lead="Nomor, tautan, dan kunci sudah disamarkan.">
  {#snippet tools()}
    <button class="btn" aria-pressed={paused} onclick={() => { paused = !paused; if (!paused) void logs.reload(); }}>{paused ? 'Lanjutkan' : 'Jeda'}</button>
  {/snippet}
  <div class="mb-4 flex flex-wrap gap-2">
    <Search label="Cari di log" />
    <label class="max-sm:w-full"><span class="sr-only">Tingkat</span>
      <select class="field" value={param('level')} onchange={(e) => setParam('level', e.currentTarget.value)}>
        <option value="">Semua tingkat</option><option value="WARN">Peringatan ke atas</option><option value="ERROR">Hanya galat</option>
      </select></label>
  </div>
  {#if !live.connected && !paused}<p class="note mb-4">Sambungan langsung belum aktif. Muat ulang untuk melihat baris baru.</p>{/if}
  <Load from={logs} rows={10}>
    {#snippet children(lines)}
      {#if lines.length}
        <ol class="rows font-mono text-[0.8125rem]">
          {#each lines as l, i (l.at + i)}
            <li class="flex flex-wrap gap-x-3 py-1.5"><time class="text-soft">{clock(l.at)}</time><span class={color[l.level] ?? 'text-soft'}>{l.level}</span><span class="font-semibold">{l.msg}</span>{#if l.attrs}<span class="min-w-0 basis-full text-soft wrap-anywhere sm:basis-auto">{l.attrs}</span>{/if}</li>
          {/each}
        </ol>
      {:else}<p class="note">Tidak ada baris yang cocok.</p>{/if}
    {/snippet}
  </Load>
</Page>
