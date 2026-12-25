<script lang="ts">
  import { resource } from '../../lib/resource.svelte.ts';
  import type { Queue } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  const queues = resource<Queue[]>(() => '/queues', 3_000);
  const names: Record<string, [string, string]> = {
    control: ['Kontrol', 'tombol dan perintah ringan'],
    ordinary: ['Biasa', 'perintah umum'],
    heavy: ['Berat', 'video, unduhan, stiker'],
    ai: ['AI', 'obrolan dengan AI'],
    'yt-dlp': ['yt-dlp', 'unduhan video dan musik'],
    'gallery-dl': ['gallery-dl', 'unduhan foto dan album'],
  };
</script>

<Page title="Antrean" back="/sistem" lead="Diperbarui tiap 3 detik. Jalur yang penuh menolak pekerjaan baru.">
  <Load from={queues} rows={6}>
    {#snippet children(list)}
      {#if list.length}
        <ul class="rows">
          {#each list as q (q.name)}
            <li class="grid grid-cols-[1fr_auto] items-center gap-x-4 gap-y-1.5 py-3">
              <span><b class="font-medium">{names[q.name]?.[0] ?? q.name}</b> <span class="text-soft">{names[q.name]?.[1] ?? ''}</span></span>
              <span class="num text-right">{#if q.saturated}<span class="tag tag-bad">penuh</span>{:else if q.nearCapacity}<span class="tag tag-warn">hampir penuh</span>{/if} {q.active + q.queued} <span class="text-soft">dari {q.max}</span></span>
              <meter class="col-span-2 h-1.5 w-full" min="0" max={q.max || 1} high={q.max * 0.8} optimum="0" value={q.active + q.queued} aria-label="Isi antrean {names[q.name]?.[0] ?? q.name}"></meter>
              {#if q.active}<span class="num col-span-2 text-soft">{q.active} sedang jalan, {q.queued} menunggu</span>{/if}
            </li>
          {/each}
        </ul>
      {:else}<p class="note">Bot sedang mulai, antrean belum siap.</p>{/if}
    {/snippet}
  </Load>
</Page>

<style>
  meter { appearance: none; border: 0; border-radius: 9px; overflow: hidden; background: var(--color-sunken); }
  meter::-webkit-meter-bar { height: 100%; border: 0; border-radius: 9px; background: var(--color-sunken); }
  meter::-webkit-meter-optimum-value, meter::-moz-meter-bar { background: var(--color-accent); }
  meter::-webkit-meter-suboptimum-value { background: var(--color-warn); }
  meter::-webkit-meter-even-less-good-value { background: var(--color-bad); }
</style>
