<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { when } from '../../lib/format.ts';
  import type { Schedule } from '../../lib/types.ts';
  import { actions, kinds } from './features.ts';
  import Sheet from '../../ui/Sheet.svelte';

  let { path, list, onsaved }: { path: string; list: Schedule[]; onsaved: () => Promise<unknown> } = $props();
  let open = $state(false);
  let draft = $state({ action: 'close', kind: 'daily', time: '22:00', day: 'senin', date: '', message: '' });
  const days = ['senin', 'selasa', 'rabu', 'kamis', 'jumat', 'sabtu', 'minggu'];

  async function pause(s: Schedule) {
    const turn = (to: boolean) => (o: object) => send('POST', `${path}/schedules/${s.id}/${to ? 'pause' : 'resume'}`, undefined, o);
    await act({ label: 'Simpan', done: s.paused ? 'Jadwal jalan lagi.' : 'Jadwal dijeda.', run: turn(!s.paused) });
    await onsaved();
  }
  async function drop(s: Schedule) {
    await act({ title: `Hapus jadwal ${actions[s.action].toLowerCase()} pukul ${s.time.replace(':', '.')}?`, label: 'Hapus jadwal', danger: true, done: 'Jadwal dihapus.', run: (o) => send('DELETE', `${path}/schedules/${s.id}`, undefined, o) });
    await onsaved();
  }
</script>

{#if list.length}
  <ul class="rows num">{#each list as s (s.id)}<li class="row flex-wrap"><span class="min-w-0 grow basis-60"><span class="font-medium">{actions[s.action]}</span> {kinds[s.kind]} pukul {s.time.replace(':', '.')}
    <span class="block truncate text-soft">{s.paused ? 'Sedang dijeda' : `Berikutnya ${when(s.nextAt)}`}{s.zone !== 'Asia/Jakarta' ? `, zona ${s.zone}` : ''}{s.message ? `. ${s.message}` : ''}</span></span>
    {#if s.error}<span class="tag tag-warn">pernah gagal</span>{/if}<span class="flex gap-2"><button class="btn" onclick={() => pause(s)}>{s.paused ? 'Lanjutkan' : 'Jeda'}</button><button class="btn" onclick={() => drop(s)}>Hapus</button></span></li>{/each}</ul>
{:else}<p class="note">Belum ada jadwal di grup ini.</p>{/if}
<button class="btn mt-4" onclick={() => (open = true)}>Tambah jadwal</button>
<p class="mt-2 text-soft">Buka dan tutup grup butuh bot jadi admin saat jadwalnya jalan. Waktu memakai WIB.</p>

<Sheet title="Tambah jadwal" label="Simpan jadwal" done="Jadwal disimpan." bind:open ready={!!draft.time && (draft.kind !== 'once' || !!draft.date) && (draft.action !== 'none' || !!draft.message.trim())} run={(o) => send('POST', `${path}/schedules`, { ...draft, day: draft.kind === 'weekly' ? draft.day : '', date: draft.kind === 'once' ? draft.date : '' }, o)} {onsaved}>
  <div class="grid grid-cols-2 gap-3">
    <label class="flex flex-col gap-1.5">Lakukan<select class="field" bind:value={draft.action}>{#each Object.entries(actions) as [value, name] (value)}<option {value}>{name}</option>{/each}</select></label>
    <label class="flex flex-col gap-1.5">Seberapa sering<select class="field" bind:value={draft.kind}><option value="daily">Setiap hari</option><option value="weekly">Setiap minggu</option><option value="once">Sekali</option></select></label>
    {#if draft.kind === 'weekly'}<label class="flex flex-col gap-1.5">Hari<select class="field capitalize" bind:value={draft.day}>{#each days as d (d)}<option>{d}</option>{/each}</select></label>{/if}
    {#if draft.kind === 'once'}<label class="flex flex-col gap-1.5">Tanggal<input class="field" type="date" bind:value={draft.date} /></label>{/if}
    <label class="flex flex-col gap-1.5">Jam<input class="field num" type="time" bind:value={draft.time} /></label>
  </div>
  <label class="flex flex-col gap-1.5">{draft.action === 'none' ? 'Pesan' : 'Pesan ke grup, boleh kosong'}<textarea class="field" bind:value={draft.message} maxlength="4000"></textarea></label>
</Sheet>
