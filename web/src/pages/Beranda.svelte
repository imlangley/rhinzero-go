<script lang="ts">
  import { number, span, took, when } from '../lib/format.ts';
  import { on } from '../lib/live.svelte.ts';
  import { resource } from '../lib/resource.svelte.ts';
  import type { Activity, Overview } from '../lib/types.ts';
  import { stateName } from '../lib/whatsapp.ts';
  import Icon from '../ui/Icon.svelte';
  import Load from '../ui/Load.svelte';
  import Page from '../ui/Page.svelte';

  const overview = resource<Overview>(() => '/overview', 30_000);
  let now = $state(Date.now());

  $effect(() => {
    const tick = setInterval(() => (now = Date.now()), 15_000);
    const offState = on('state', () => void overview.reload());
    const offActivity = on('activity', (a) => {
      if (overview.data) overview.set({ ...overview.data, recent: [a, ...overview.data.recent].slice(0, 20) });
    });
    return () => {
      clearInterval(tick);
      offState();
      offActivity();
    };
  });

  function sentence(o: Overview): string {
    if (o.level === 'starting') return 'Bot sedang mulai.';
    if (o.whatsapp && o.whatsapp !== 'connected') return `Bot jalan, ${stateName(o.whatsapp).replace(/^Sesi/, 'sesi')}${o.since ? ` sejak ${when(o.since, now)}` : ''}.`;
    const up = `nyala ${span(now - o.started)}`;
    return o.attention.length ? `Bot jalan, ${o.attention.length} hal perlu dilihat, ${up}.` : `Bot jalan normal, ${up}.`;
  }
  const tone = { ok: 'bg-good', warn: 'bg-warn', down: 'bg-bad', starting: 'bg-edge' };
  const figures: Record<string, string> = { chats: 'Chat grup', commands: 'Perintah', failed: 'Gagal', credits: 'Kredit terpakai' };
  const results: Record<Activity['result'], string> = { ok: 'selesai', failed: 'gagal', rejected: 'ditolak', help: 'bantuan' };
</script>

<Page title="Beranda" wide>
  <Load from={overview} rows={8}>
    {#snippet children(o)}
      <p class="-mt-2 flex items-start gap-3 text-[1.375rem] leading-snug font-semibold text-balance sm:text-2xl">
        <span class="mt-2.5 size-2.5 shrink-0 rounded-full {tone[o.level]}" aria-hidden="true"></span>{sentence(o)}
      </p>

      <div class="gap-x-12 xl:grid xl:grid-cols-2"><div class="min-w-0">
      {#if o.attention.length}
        <section class="mt-8" aria-labelledby="attention">
          <h2 id="attention" class="mb-2">Perlu perhatian</h2>
          <ul class="rows">
            {#each o.attention as a (a.id)}
              <li class="row flex-wrap">
                <span class={a.level === 'down' ? 'text-bad' : 'text-warn'}><Icon name="alert" /></span>
                <span class="min-w-0 grow basis-48">{a.title}{#if a.since}<span class="text-soft">{' · '}{span(now - a.since)}</span>{/if}</span>
                <a class="btn max-sm:ml-8" href={a.link}>{a.label}</a>
              </li>
            {/each}
          </ul>
        </section>
      {/if}

      <section class="mt-8" aria-labelledby="today">
        <div class="card"><table class="num w-full border-collapse text-right">
          <caption class="sr-only">Angka hari ini dibanding rata-rata 7 hari</caption>
          <thead><tr class="border-b border-line text-soft">
            <th id="today" scope="col" class="py-2 text-left text-base font-semibold text-ink">Hari ini</th>
            <th scope="col" class="w-24 py-2 font-normal">sekarang</th><th scope="col" class="w-24 py-2 font-normal">biasanya</th>
          </tr></thead>
          <tbody>
            {#each o.today as f (f.name)}
              <tr class="border-b border-line">
                <th scope="row" class="py-2.5 text-left font-normal">{figures[f.name] ?? f.name}</th>
                <td class="py-2.5 font-semibold">{number(f.today)}</td>
                <td class="py-2.5 text-soft">{f.usual ? number(f.usual) : 'belum ada'}</td>
              </tr>
            {/each}
          </tbody>
        </table></div>
        <a class="btn btn-quiet mt-2 -ml-4" href="/laporan">Lihat laporan<Icon name="next" size={18} /></a>
      </section>

      </div>
      <section class="mt-8 min-w-0" aria-labelledby="recent">
        <h2 id="recent" class="mb-2">Terbaru</h2>
        {#if o.recent.length}
          <ol class="rows">
            {#each o.recent as a, i (a.at + a.command + i)}
              <li class="num flex items-center gap-3 py-2">
                <time class="w-12 shrink-0 text-soft">{when(a.at, now).slice(-5)}</time>
                <span class="min-w-0 grow truncate font-medium">{a.command}<span class="font-normal text-soft">{a.group ? ' di grup' : ' di chat pribadi'}</span></span>
                <span class={a.result === 'failed' ? 'text-bad' : 'text-soft'}>{results[a.result]}</span>
                <span class="w-18 shrink-0 text-right text-soft">{took(a.ms)}</span>
              </li>
            {/each}
          </ol>
        {:else}
          <p class="note">Belum ada perintah sejak bot menyala. Yang baru langsung muncul di sini.</p>
        {/if}
      </section></div>
    {/snippet}
  </Load>
</Page>
