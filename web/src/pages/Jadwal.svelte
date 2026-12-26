<script lang="ts">
  import { act } from '../lib/actions.svelte.ts';
  import { send } from '../lib/api.ts';
  import { number, when } from '../lib/format.ts';
  import { resource } from '../lib/resource.svelte.ts';
  import type { Agenda, BroadcastPlan } from '../lib/types.ts';
  import Load from '../ui/Load.svelte';
  import Page from '../ui/Page.svelte';
  import { actions, kinds } from './grup/features.ts';

  const agenda = resource<Agenda>(() => '/agenda', 60_000);
  const plans = resource<BroadcastPlan[]>(() => '/broadcast-plans', 60_000);
  const waiting = $derived((plans.data ?? []).filter((p) => p.status === 'scheduled').toSorted((a, b) => a.sendAt - b.sendAt));
  type Job = Agenda['schedules'][number];

  async function pause(s: Job) {
    await act({ label: 'Simpan', done: s.paused ? 'Jadwal jalan lagi.' : 'Jadwal dijeda.', run: (o) => send('POST', `/groups/${s.groupId}/schedules/${s.id}/${s.paused ? 'resume' : 'pause'}`, undefined, o) });
    await agenda.reload();
  }
  async function drop(s: Job) {
    await act({ title: `Hapus jadwal di ${s.group}?`, detail: `${actions[s.action]} ${kinds[s.kind]} pukul ${s.time.replace(':', '.')}.`, label: 'Hapus jadwal', danger: true, done: 'Jadwal dihapus.', run: (o) => send('DELETE', `/groups/${s.groupId}/schedules/${s.id}`, undefined, o) });
    await agenda.reload();
  }
  async function cancel(r: Agenda['reminders'][number]) {
    await act({ title: `Batalkan pengingat ${r.name}?`, detail: `${r.series ? `Pengingat berulang, sisa ${number(r.left)} kali` : 'Pengingat sekali'}, ${when(r.due)}. User tidak diberi tahu.`, label: 'Batalkan pengingat', danger: true, done: 'Pengingat dibatalkan.', run: (o) => send('DELETE', `/users/${r.userId}/reminders/${r.id}`, undefined, o) });
    await agenda.reload();
  }
</script>

<Page title="Jadwal" wide lead="Semua yang akan dikirim atau dilakukan bot sendiri. Waktu memakai WIB.">
  <div class="gap-x-12 xl:grid xl:grid-cols-2">
    <div class="min-w-0">
      <section aria-labelledby="grup">
        <h2 id="grup" class="mb-2">Jadwal grup</h2>
        <Load from={agenda} rows={4}>
          {#snippet children(a)}
            {#if a.schedules.length}
              <ul class="rows num">{#each a.schedules as s (s.id)}<li class="row flex-wrap">
                <span class="min-w-0 grow basis-60"><a class="block truncate font-medium text-accent" href="/grup/{s.groupId}?bagian=jadwal">{s.group}</a><span class="block text-soft">{actions[s.action]} {kinds[s.kind]} pukul {s.time.replace(':', '.')}. {s.paused ? 'Sedang dijeda' : `Berikutnya ${when(s.nextAt)}`}</span></span>
                {#if s.error}<span class="tag tag-warn">pernah gagal</span>{/if}
                <span class="flex gap-2"><button class="btn" onclick={() => pause(s)}>{s.paused ? 'Lanjutkan' : 'Jeda'}</button><button class="btn" onclick={() => drop(s)}>Hapus</button></span></li>{/each}</ul>
            {:else}<p class="note">Belum ada jadwal grup. Buat dari halaman grupnya.</p>{/if}
          {/snippet}
        </Load>
      </section>
      <section class="mt-8" aria-labelledby="siar">
        <h2 id="siar" class="mb-2">Siaran terjadwal</h2>
        <Load from={plans} rows={2}>
          {#snippet children()}
            {#if waiting.length}<ul class="rows num">{#each waiting as p (p.id)}<li class="row"><span class="min-w-0 grow"><span class="block truncate font-medium">{p.name}</span><span class="block text-soft">{when(p.sendAt)} ke {number(p.targets.length)} grup</span></span></li>{/each}</ul>
              <a class="btn btn-quiet mt-2 -ml-4" href="/siaran?bagian=simpanan">Atur di Siaran</a>
            {:else}<p class="note">Tidak ada siaran yang menunggu.</p>{/if}
          {/snippet}
        </Load>
      </section>
    </div>
    <section class="min-w-0 max-xl:mt-8" aria-labelledby="ingat">
      <h2 id="ingat">Pengingat user</h2>
      <p class="mb-2 text-soft">Isinya pribadi, jadi tidak tampil di sini. Bukanya dari halaman user dan tercatat.</p>
      <Load from={agenda} rows={6}>
        {#snippet children(a)}
          {#if a.reminders.length}
            <ul class="rows num">{#each a.reminders as r (r.userId + r.id)}<li class="row"><span class="min-w-0 grow"><a class="block truncate font-medium text-accent" href="/user/{r.userId}">{r.name}</a><span class="block truncate text-soft">{when(r.due)}, {r.chat}{r.series ? `, berulang, sisa ${number(r.left)} kali` : ''}</span></span><button class="btn" onclick={() => cancel(r)}>Batalkan</button></li>{/each}</ul>
            {#if a.reminderTotal > a.reminders.length}<p class="num mt-2 text-soft">Tampil {number(a.reminders.length)} yang paling dekat dari {number(a.reminderTotal)}.</p>{/if}
          {:else}<p class="note">Tidak ada pengingat yang menunggu.</p>{/if}
        {/snippet}
      </Load>
    </section>
  </div>
</Page>
