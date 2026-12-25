<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number, when } from '../../lib/format.ts';
  import { on } from '../../lib/live.svelte.ts';
  import { resource, type Resource } from '../../lib/resource.svelte.ts';
  import type { BroadcastPlan, Broadcasts, BroadcastRun } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';

  // The batches being sent now (live), or the finished ones.
  let { from, live = false, plans, onagain }: { from: Resource<Broadcasts>; live?: boolean; plans?: BroadcastPlan[]; onagain?: (p: BroadcastPlan) => unknown } = $props();
  const kept = (r: BroadcastRun) => plans?.find((p) => p.runId === r.id);
  const runs = $derived(from.data?.runs.filter((r) => from.data!.running.includes(r.id) === live) ?? []);
  let open = $state('');
  const detail = resource<BroadcastRun>(() => (open ? `/broadcasts/${open}` : null));
  $effect(() => on('broadcast', (e) => { if (e.id === open) void detail.reload(); }));

  const status: Record<BroadcastRun['status'], string> = { running: 'berjalan', done: 'selesai', stopped: 'dihentikan', interrupted: 'terputus saat bot mati' };
  const results = [['failed', 'Gagal'], ['unknown', 'Tidak pasti, tidak dikirim ulang'], ['pending', 'Belum dikirim'], ['sending', 'Sedang dikirim'], ['sent', 'Terkirim']] as const;
  const kinds: Record<string, string> = { text: 'Teks', image: 'Gambar', video: 'Video', audio: 'Audio', sticker: 'Stiker', document: 'Dokumen' };
  const tried = (r: BroadcastRun) => r.sent + r.failed + r.unknown;

  async function stop(r: BroadcastRun) {
    await act({ title: 'Hentikan siaran?', detail: `Sudah terkirim ke ${number(r.sent)} grup. Sisanya tidak dikirim.`, label: 'Hentikan', danger: true, done: 'Siaran dihentikan.', run: (o) => send('POST', `/broadcasts/${r.id}/stop`, undefined, o) });
    await from.reload();
  }
</script>

{#snippet counts(r: BroadcastRun)}
  {number(r.sent)} terkirim{r.failed ? `, ${number(r.failed)} gagal` : ''}{r.unknown ? `, ${number(r.unknown)} tidak pasti` : ''}
{/snippet}

{#if live}
  {#each runs as r (r.id)}
    <section class="mb-8 rounded-md bg-tint p-4" aria-label="Siaran yang berjalan">
      <div class="flex flex-wrap items-center gap-3"><p class="num min-w-0 grow font-semibold" role="status">Mengirim {number(tried(r))} dari {number(r.total)} grup<span class="block font-normal">{@render counts(r)}</span></p>
        <button class="btn btn-bad" onclick={() => stop(r)}>Hentikan</button></div>
      <div class="mt-3 h-2 overflow-hidden rounded-full bg-raised" aria-hidden="true"><div class="h-full origin-left bg-accent transition-transform duration-300" style:transform="scaleX({tried(r) / Math.max(1, r.total)})"></div></div>
    </section>
  {/each}
{:else}
  <section class="max-w-3xl" aria-label="Riwayat">
    <Load {from} rows={3}>
      {#snippet children()}
        {#if runs.length}
          <ul class="rows num">
            {#each runs as r (r.id)}
              <li>
                <button class="row" aria-expanded={open === r.id} onclick={() => (open = open === r.id ? '' : r.id)}><span class="min-w-0 grow"><span class="block">{when(r.createdAt)}, {kept(r)?.name ?? kinds[r.kind] ?? r.kind} ke {number(r.total)} grup</span><span class="block text-soft">{@render counts(r)}{r.origin === 'whatsapp' ? ', lewat .bc' : ''}</span></span>
                  <span class="tag {r.status === 'done' && !r.failed && !r.unknown ? 'tag-good' : r.status === 'done' ? 'tag-warn' : ''}">{status[r.status]}</span></button>
                {#if open === r.id}
                  <div class="mb-3 rounded-md bg-sunken p-3">
                    <Load from={detail} rows={2}>
                      {#snippet children(d)}
                        {#each results as [key, label] (key)}
                          {#if d.targets?.some((t) => t.status === key)}<p class="mb-2 last:mb-0"><b class="font-semibold">{label}:</b> {d.targets.filter((t) => t.status === key).map((t) => t.name).join(', ')}</p>{/if}
                        {/each}
                      {/snippet}
                    </Load>
                    {#snippet resend(p: BroadcastPlan)}<button class="btn mt-3" onclick={() => onagain?.(p)}>Siapkan ulang untuk {number(r.failed)} grup yang gagal</button>{/snippet}
                    {#if r.failed}{#if kept(r)}{@render resend(kept(r)!)}{:else}<p class="mt-2 text-soft">Isinya sudah tidak tersimpan, jadi tidak bisa dikirim ulang dari sini.</p>{/if}{/if}
                  </div>
                {/if}
              </li>
            {/each}
          </ul>
        {:else}<p class="text-soft">Belum ada siaran.</p>{/if}
      {/snippet}
    </Load>
  </section>
{/if}
