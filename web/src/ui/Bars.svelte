<script lang="ts">
  import { number } from '../lib/format.ts';

  // A few days side by side. The values stay readable as text.
  let { label, days }: { label: string; days: { day: string; value: number }[] } = $props();
  const top = $derived(Math.max(1, ...days.map((d) => d.value)));
  const name = (day: string) => new Date(day + 'T12:00:00+07:00').toLocaleDateString('id-ID', { weekday: 'short', timeZone: 'Asia/Jakarta' });
</script>

<ol class="num flex items-end gap-2" aria-label={label}>
  {#each days as d (d.day)}
    <li class="flex min-w-0 flex-1 flex-col items-center gap-1 text-[0.8125rem] text-soft">
      <span class="text-ink">{number(d.value)}</span>
      <span class="w-full max-w-12 rounded-t-md bg-accent" style:height="{Math.max(2, Math.round((d.value / top) * 96))}px" aria-hidden="true"></span>
      <span>{name(d.day)}</span>
    </li>
  {/each}
</ol>
