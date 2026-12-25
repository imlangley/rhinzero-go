<script lang="ts">
  import { act, inParts } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { Sticker } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';

  let { url }: { url: (hash: string) => string } = $props();
  const found = resource<{ done: number; total: number; ready: boolean; groups: Sticker[][] }>(() => '/sticker-twins');
  let handled = $state.raw<string[]>([]);
  let keep = $state<Record<string, string>>({}); // first sticker of a group: the one to keep

  // The search runs on the server; the page asks again until it is done.
  $effect(() => {
    if (!found.data || found.data.ready || found.loading) return;
    const timer = setTimeout(() => void found.reload(), 1000);
    return () => clearTimeout(timer);
  });
  const groups = $derived((found.data?.groups ?? []).map((g) => g.filter((s) => !s.off && !handled.includes(s.hash))).filter((g) => g.length > 1));
  const kept = (g: Sticker[]) => g.find((s) => s.hash === keep[g[0]!.hash]) ?? g[0]!;
  const rest = (list: Sticker[][]) => list.flatMap((g) => g.filter((s) => s.hash !== kept(g).hash).map((s) => s.hash));

  const others = $derived(rest(groups));

  async function off(hashes: string[]) {
    const ok = await act({
      label: 'Matikan', done: `${number(hashes.length)} stiker kembar dimatikan.`, run: (o) => inParts(hashes, o, (part, one) => send('POST', '/sticker-bulk/off', { hashes: part }, one)),
      undo: async (o) => { await inParts(hashes, o, (part, one) => send('POST', '/sticker-bulk/on', { hashes: part }, one)); handled = handled.filter((h) => !hashes.includes(h)); },
    });
    if (ok) handled = [...handled, ...hashes];
  }
  async function drop(hashes: string[]) {
    if (await act({ title: `Hapus ${number(hashes.length)} stiker kembar selamanya?`, detail: 'Stiker yang kamu pilih untuk disimpan tetap ada. Yang dihapus tidak bisa dikembalikan.', label: 'Hapus selamanya', danger: true, done: `${number(hashes.length)} stiker dihapus.`, run: (o) => inParts(hashes, o, (part, one) => send('POST', '/sticker-bulk/delete', { hashes: part }, one)) })) handled = [...handled, ...hashes];
  }
</script>

<Load from={found} rows={4}>
  {#snippet children(d)}
    {#if !d.ready}
      <p class="mb-2" role="status">Membandingkan stiker, {number(d.done)} dari {number(d.total)}.</p>
      <div class="h-2 max-w-md overflow-hidden rounded-full bg-sunken" aria-hidden="true"><div class="h-full origin-left bg-accent transition-transform duration-300" style:transform="scaleX({d.done / Math.max(1, d.total)})"></div></div>
    {:else if groups.length}
      <div class="mb-4 flex flex-wrap items-center gap-2"><p class="num min-w-0 grow basis-64">{number(groups.length)} kelompok gambar yang mirip. Ketuk stiker yang mau disimpan, sisanya bisa dimatikan.</p>
        <button class="btn" onclick={() => off(others)}>Matikan {number(others.length)} kembaran</button><button class="btn btn-bad" onclick={() => drop(others)}>Hapus {number(others.length)} kembaran</button></div>
      <ul class="grid gap-3 xl:grid-cols-2">
        {#each groups as g (g[0]!.hash)}
          <li class="flex flex-wrap items-center gap-3 rounded-lg bg-raised p-3">
            <div class="flex min-w-0 grow flex-wrap gap-1.5" role="radiogroup" aria-label="Stiker yang disimpan">
              {#each g as s, i (s.hash)}<label class="relative block size-20 cursor-pointer rounded-md bg-raised p-1.5 has-checked:bg-tint has-checked:outline-2 has-checked:outline-accent"><input class="absolute top-1 left-1 size-4" type="radio" name={g[0]!.hash} aria-label="Simpan stiker {i + 1}" checked={kept(g).hash === s.hash} onchange={() => (keep[g[0]!.hash] = s.hash)} /><img src="{url(s.hash)}/small" alt="" loading="lazy" width="80" height="80" class="size-full object-contain" /></label>{/each}
            </div>
            <div class="flex gap-2"><button class="btn" onclick={() => off(rest([g]))}>Matikan lainnya</button><button class="btn btn-bad" onclick={() => drop(rest([g]))}>Hapus lainnya</button></div>
          </li>
        {/each}
      </ul>
    {:else}<p class="note">Tidak ada stiker kembar dari {number(d.total)} stiker.</p>{/if}
  {/snippet}
</Load>
