<script lang="ts">
  import { bytes, number, took, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param } from '../../lib/router.svelte.ts';
  import type { Health, Settings } from '../../lib/types.ts';
  import Chart from '../../ui/Chart.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Pick from '../../ui/Pick.svelte';
  import SettingRows from '../../ui/SettingRows.svelte';

  const health = resource<Health>(() => `/health-history?hours=${param('jam') || 24}`, 60_000);
  const settings = resource<Settings>(() => '/settings');
  const states: Record<Health['services'][number]['state'], [string, string]> = { ok: ['jalan', 'tag-good'], failing: ['sering gagal', 'tag-bad'], quiet: ['belum dipakai 15 menit ini', ''] };
  const offline = $derived(health.data?.samples.filter((s) => !s.online).length ?? 0);
</script>

<Page title="Kesehatan" back="/sistem" wide>
  {#snippet tools()}<Pick label="Rentang" name="jam" options={[['', '24 jam'], ['168', '7 hari'], ['720', '30 hari']]} />{/snippet}
  <Load from={health} rows={8}>
    {#snippet children(h)}
      <div class="grid gap-x-12 gap-y-10 xl:grid-cols-2">
        <section class="min-w-0" aria-labelledby="layanan">
          <h2 id="layanan" class="mb-2">Layanan luar</h2>
          <ul class="rows num">
            {#each h.services as s (s.name)}
              <li class="row"><span class="min-w-0 grow"><span class="block font-medium">{s.name}</span><span class="block text-soft">{s.today ? `Hari ini ${number(s.today)} panggilan, ${number(s.failed)} gagal, rata-rata ${took(s.averageMs)}` : 'Belum dipanggil hari ini'}</span></span>
                <span class="tag shrink-0 {s.set ? states[s.state][1] : 'tag-warn'}">{s.set ? states[s.state][0] : 'belum diatur'}</span></li>
            {/each}
            <li><a class="row" href="/sistem/unduhan"><span class="min-w-0 grow"><span class="block font-medium">yt-dlp dan gallery-dl</span><span class="block text-soft">Versi, hasil per situs, dan cookie ada di Unduhan</span></span></a></li>
          </ul>
          <p class="mt-2 text-soft">Dihitung dari panggilan sungguhan. Panel tidak memanggil layanan berbayar hanya untuk memeriksa.</p>
        </section>
        <section class="min-w-0" aria-labelledby="sambungan">
          <h2 id="sambungan" class="mb-2">WhatsApp dan peringatan</h2>
          {#if h.samples.length}<p class="num mb-4">{offline ? `Tidak tersambung di ${number(offline)} dari ${number(h.samples.length)} titik pemeriksaan.` : 'Selalu tersambung di rentang ini.'} <a class="text-accent underline" href="/sistem/whatsapp">Riwayat sambungan</a></p>{/if}
          <SettingRows from={settings} group="Peringatan" />
          <p class="mt-2 text-soft">Dikirim ke nomor owner pertama kalau masalahnya bertahan lebih dari semenit. Masalah yang sama paling cepat dikabari lagi besoknya.</p>
        </section>
        {#if h.samples.length > 1}
          <section class="min-w-0" aria-labelledby="ram"><h2 id="ram" class="mb-2">RAM bot{#if h.memory} <span class="num font-normal text-soft">sekarang {bytes(h.memory)}{h.memoryHigh ? ` dari ${bytes(h.memoryHigh)}` : ''}</span>{/if}</h2>
            <Chart line label="RAM bot" points={h.samples.map((s) => ({ name: when(s.at), value: s.memory }))} show={bytes} /></section>
          <section class="min-w-0" aria-labelledby="antre"><h2 id="antre" class="mb-2">Pekerjaan menunggu</h2>
            <Chart line label="Pekerjaan menunggu" points={h.samples.map((s) => ({ name: when(s.at), value: s.waiting }))} show={(n) => `${number(n)} pekerjaan`} /></section>
          {#if h.diskTotal}<section class="min-w-0" aria-labelledby="disk"><h2 id="disk" class="mb-2">Disk terpakai <span class="num font-normal text-soft">kosong {bytes(h.diskFree)} dari {bytes(h.diskTotal)}</span></h2>
            <Chart line label="Disk terpakai" points={h.samples.map((s) => ({ name: when(s.at), value: Math.max(0, h.diskTotal - s.diskFree) }))} show={bytes} /></section>{/if}
        {:else}<p class="note xl:col-span-2">Grafik RAM, disk, dan antrean muncul setelah beberapa menit. Bot mencatatnya setiap 5 menit dan menyimpannya 30 hari.</p>{/if}
      </div>
    {/snippet}
  </Load>
</Page>
