<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number, when } from '../../lib/format.ts';
  import type { Resource } from '../../lib/resource.svelte.ts';
  import type { BroadcastPlan, TargetList } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';

  // Drafts, scheduled broadcasts, and the ones sent in the last week.
  let { plans, lists, onopen }: { plans: Resource<BroadcastPlan[]>; lists: Resource<TargetList[]>; onopen: (p: BroadcastPlan, copy?: boolean) => void } = $props();
  const status: Record<BroadcastPlan['status'], [string, string]> = { draft: ['draf', ''], scheduled: ['terjadwal', 'tag-good'], sending: ['sedang dikirim', ''], sent: ['sudah dikirim', ''], missed: ['terlewat', 'tag-warn'], failed: ['tidak terkirim', 'tag-bad'] };
  const order: BroadcastPlan['status'][] = ['scheduled', 'sending', 'missed', 'failed', 'draft', 'sent'];
  const sorted = $derived((plans.data ?? []).toSorted((a, b) => order.indexOf(a.status) - order.indexOf(b.status) || (a.status === 'scheduled' ? a.sendAt - b.sendAt : b.at - a.at)));

  async function drop(p: BroadcastPlan) {
    await act({ title: `Hapus "${p.name}"?`, detail: p.status === 'scheduled' ? 'Siaran ini tidak akan dikirim.' : p.status === 'sent' ? 'Yang sudah terkirim di grup tidak ditarik.' : 'Isi dan medianya ikut terhapus.', label: 'Hapus', danger: true, done: 'Dihapus.', run: (o) => send('DELETE', `/broadcast-plans/${p.id}`, undefined, o) });
    await plans.reload();
  }
  async function dropList(l: TargetList) {
    await act({ label: 'Hapus daftar', done: 'Daftar dihapus.', run: (o) => send('DELETE', `/target-lists/${l.id}`, undefined, o),
      undo: async (o) => { await send('POST', '/target-lists', { name: l.name, targets: l.targets.map((t) => t.id) }, o); await lists.reload(); } });
    await lists.reload();
  }
</script>

<div class="gap-x-12 xl:grid xl:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
  <section aria-labelledby="simpanan">
    <h2 id="simpanan" class="mb-2">Siaran</h2>
    <Load from={plans} rows={3}>
      {#snippet children()}
        {#if sorted.length}
          <ul class="rows num">
            {#each sorted as p (p.id)}
              <li class="row flex-wrap">
                <span class="min-w-0 grow basis-60"><span class="block truncate font-medium">{p.name}</span>
                  <span class="block text-soft">{p.sendAt ? `${when(p.sendAt)} WIB, ` : p.status === 'sent' ? `${when(p.at)}, ` : ''}{p.targets.length ? `${number(p.targets.length)} grup` : 'belum ada tujuan'}{p.mime ? ', dengan media' : ''}</span>
                  {#if p.problem}<span class="block text-warn">{p.problem}</span>{/if}</span>
                <span class="tag {status[p.status][1]}">{status[p.status][0]}</span>
                {#if p.status === 'sent'}<button class="btn" onclick={() => onopen(p, true)}>Pakai lagi</button>{:else if p.status !== 'sending'}<button class="btn" onclick={() => onopen(p)}>Buka</button>{/if}
                {#if p.status !== 'sending'}<button class="btn" onclick={() => drop(p)}>Hapus</button>{/if}
              </li>
            {/each}
          </ul>
        {:else}<p class="note">Belum ada draf atau jadwal. Simpan dari bagian Tulis.</p>{/if}
        <p class="mt-2 text-soft">Paling banyak 20 simpanan. Yang sudah dikirim disimpan 7 hari, lalu isinya dihapus.</p>
      {/snippet}
    </Load>
  </section>
  <section class="max-xl:mt-8" aria-labelledby="daftar">
    <h2 id="daftar" class="mb-2">Daftar grup</h2>
    <Load from={lists} rows={2}>
      {#snippet children(all)}
        {#if all.length}<ul class="rows num">{#each all as l (l.id)}<li class="row"><span class="min-w-0 grow"><span class="block truncate font-medium">{l.name}</span><span class="block truncate text-soft">{number(l.targets.length)} grup: {l.targets.map((t) => t.name).join(', ')}</span></span><button class="btn" onclick={() => dropList(l)}>Hapus</button></li>{/each}</ul>
        {:else}<p class="note">Belum ada. Pilih grup di bagian Tulis, lalu Simpan pilihan ini.</p>{/if}
      {/snippet}
    </Load>
  </section>
</div>
