<script lang="ts">
  // Many values in a row. One label line tells the value under the pointer, and
  // the arrow keys move through them, so nothing is only in the picture.
  let { label, points, show, line = false, from = 0 }: { label: string; points: { name: string; value: number; bad?: boolean }[]; show: (value: number) => string; line?: boolean; from?: number } = $props();
  let at = $state(-1);
  const high = 100;
  const top = $derived(Math.max(...points.map((p) => p.value), from + 1e-9));
  const y = (v: number) => high - ((v - from) / (top - from)) * (high - 4);
  const peak = $derived(points.reduce((best, p, i) => (p.value > points[best]!.value ? i : best), 0));
  const told = $derived(points[at] ?? points[peak]);
  const path = $derived(points.map((p, i) => `${i ? 'L' : 'M'}${i + 0.5} ${y(p.value).toFixed(2)}`).join(''));

  function move(e: PointerEvent & { currentTarget: HTMLElement }) {
    const box = e.currentTarget.getBoundingClientRect();
    at = Math.min(points.length - 1, Math.max(0, Math.floor(((e.clientX - box.left) / box.width) * points.length)));
  }
  function keys(e: KeyboardEvent) {
    const step = { ArrowRight: 1, ArrowLeft: -1 }[e.key];
    if (!step) return;
    e.preventDefault();
    at = Math.min(points.length - 1, Math.max(0, (at < 0 ? peak : at) + step));
  }
</script>

{#if points.length}
  <div>
    <p class="num mb-1.5 text-soft"><span class="font-medium text-ink">{told!.name}</span> {show(told!.value)}{at < 0 ? ' (tertinggi)' : ''}</p>
    <div class="relative h-28 touch-pan-y rounded-sm" role="slider" tabindex="0" aria-label={label} aria-valuemin={0} aria-valuemax={points.length - 1} aria-valuenow={at < 0 ? peak : at} aria-valuetext="{told!.name}, {show(told!.value)}" onpointermove={move} onpointerdown={move} onpointerleave={() => (at = -1)} onkeydown={keys} onblur={() => (at = -1)}>
      <svg viewBox="0 0 {points.length} {high}" preserveAspectRatio="none" class="size-full overflow-visible" aria-hidden="true">
        {#if line}
          <path d="{path}L{points.length - 0.5} {high}L0.5 {high}Z" class="fill-tint" />
          <path d={path} fill="none" class="stroke-accent" stroke-width="2" vector-effect="non-scaling-stroke" stroke-linejoin="round" />
          {#each points as p, i (i)}{#if p.bad}<rect x={i} y={high - 4} width="1" height="4" class="fill-bad" />{/if}{/each}
          {#if at >= 0}<path d="M{at + 0.5} 0V{high}" class="stroke-edge" stroke-width="1" vector-effect="non-scaling-stroke" />{/if}
        {:else}
          {#each points as p, i (i)}<rect x={i + 0.12} y={Math.min(y(p.value), high - 1)} width="0.76" height={Math.max(high - y(p.value), 1)} class={i === at || (at < 0 && i === peak) ? 'fill-accent' : 'fill-accent/45'} />{/each}
        {/if}
      </svg>
      <span class="pointer-events-none absolute inset-x-0 bottom-0 border-b border-line"></span>
    </div>
    <p class="num mt-1 flex justify-between text-[0.8125rem] text-soft" aria-hidden="true"><span>{points[0]!.name}</span>{#if points.length > 4}<span>{points[Math.floor(points.length / 2)]!.name}</span>{/if}<span>{points.at(-1)!.name}</span></p>
  </div>
{/if}
