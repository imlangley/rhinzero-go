<script lang="ts">
  import { number, took } from '../lib/format.ts';
  import { resource } from '../lib/resource.svelte.ts';
  import { param } from '../lib/router.svelte.ts';
  import type { Report, ReportLine } from '../lib/types.ts';
  import Chart from '../ui/Chart.svelte';
  import Icon from '../ui/Icon.svelte';
  import Load from '../ui/Load.svelte';
  import Page from '../ui/Page.svelte';
  import Pick from '../ui/Pick.svelte';

  const days = $derived(param('hari') || '7');
  const report = resource<Report>(() => `/report?days=${days}`);
  const measures = { commands: 'Perintah', credits: 'Kredit terpakai', chats: 'Chat grup', failed: 'Perintah gagal' } as const;
  type Measure = keyof typeof measures;
  let measure = $state<Measure>('commands');
  const units: Record<Measure, string> = { commands: 'perintah', credits: 'kredit', chats: 'chat', failed: 'gagal' };
  const dayName = new Intl.DateTimeFormat('id-ID', { weekday: 'short', day: 'numeric', month: 'short', timeZone: 'Asia/Jakarta' });
  const name = (day: string) => dayName.format(new Date(day + 'T12:00:00+07:00'));
  const total = (r: Report, key: Measure) => r.days.reduce((n, d) => n + d[key], 0);
  const value = (r: Report) => r.plans.reduce((n, p) => n + p.users * p.price, 0);
</script>

{#snippet ranking(title: string, list: ReportLine[], unit: string, base: string, empty: string)}
  <section class="min-w-0" aria-label={title}>
    <h2 class="mb-2">{title}</h2>
    {#if list.length}
      <ol class="rows num">
        {#each list.slice(0, 10) as l, i (l.id ?? l.name)}
          {#snippet cells()}<span class="w-6 shrink-0 text-soft">{i + 1}</span><span class="min-w-0 grow truncate font-medium">{l.name}</span>
            <span class="shrink-0 text-right">{number(l.runs)} {unit}<span class="block text-soft">{l.failed ? `${number(l.failed)} gagal` : ''}{l.failed && l.averageMs ? ', ' : ''}{l.averageMs ? took(l.averageMs) : ''}{l.credits ? `${l.averageMs || l.failed ? ', ' : ''}${number(l.credits)} kredit` : ''}</span></span>{/snippet}
          <li>{#if base}<a class="row" href="{base}{l.id ?? encodeURIComponent(l.name)}">{@render cells()}</a>{:else}<span class="row">{@render cells()}</span>{/if}</li>
        {/each}
      </ol>
    {:else}<p class="note">{empty}</p>{/if}
  </section>
{/snippet}

<Page title="Laporan" wide>
  {#snippet tools()}
    <Pick label="Rentang" name="hari" options={[['', '7 hari'], ['30', '30 hari'], ['90', '90 hari']]} />
    <a class="btn" href="/api/v1/report.csv?days={days}" download><Icon name="save" />Unduh CSV</a>
  {/snippet}
  <Load from={report} rows={8}>
    {#snippet children(r)}
      <section aria-labelledby="harian">
        <h2 id="harian" class="sr-only">Per hari</h2>
        <div class="mb-4 grid grid-cols-2 gap-2 lg:grid-cols-4" role="group" aria-label="Angka yang digambar">
          {#each Object.entries(measures) as [key, label] (key)}
            <button class="rounded-lg px-4 py-3 text-left {measure === key ? 'bg-tint' : 'bg-raised hover:bg-tint'}" aria-pressed={measure === key} onclick={() => (measure = key as Measure)}><span class="block {measure === key ? 'font-medium text-accent' : 'text-soft'}">{label}</span><span class="num block text-xl font-semibold">{number(total(r, key as Measure))}</span></button>
          {/each}
        </div>
        <Chart label="{measures[measure]} per hari" points={r.days.map((d) => ({ name: name(d.day), value: d[measure] }))} show={(n) => `${number(n)} ${units[measure]}`} />
      </section>

      <div class="mt-10 grid gap-x-12 gap-y-10 lg:grid-cols-2">
        {@render ranking('Perintah paling dipakai', r.commands, 'kali', '/sistem/perintah?q=', 'Belum ada perintah di rentang ini.')}
        {@render ranking('User paling aktif', r.users, 'perintah', '/user/', 'Belum ada user yang memakai kredit di rentang ini.')}
        {@render ranking('Grup paling ramai', r.groups, 'chat', '/grup/', 'Belum ada chat grup yang dihitung.')}
        {@render ranking('Unduhan per situs', r.sites, 'unduhan', '', 'Belum ada unduhan di rentang ini.')}
        <section class="min-w-0" aria-labelledby="paket">
          <h2 id="paket" class="mb-2">Paket yang sedang dipakai</h2>
          <div class="card"><table class="num w-full text-right">
            <thead class="text-soft"><tr class="border-b border-line"><th class="py-2 text-left font-normal" scope="col">Paket</th><th class="py-2 font-normal" scope="col">User</th><th class="py-2 font-normal" scope="col">Harga</th></tr></thead>
            <tbody>{#each r.plans as p (p.name)}<tr class="border-b border-line"><th scope="row" class="py-2.5 text-left font-medium">{p.name}</th><td>{number(p.users)}</td><td>{p.price ? `Rp${number(p.price)}` : 'gratis'}</td></tr>{/each}</tbody>
          </table></div>
          <p class="num mt-2 text-soft">Perkiraan nilai Rp{number(value(r))}: jumlah user dikali harga paket. Bukan uang yang masuk, karena bot tidak mencatat pembayaran.</p>
        </section>
      </div>
    {/snippet}
  </Load>
</Page>
