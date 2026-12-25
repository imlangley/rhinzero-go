<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number, span, took, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { Downloads } from '../../lib/types.ts';
  import FileButton from '../../ui/FileButton.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  const month = 30 * 86400_000;
  const page = resource<Downloads>(() => '/downloads');
  const versions = resource<Record<string, string>>(() => '/tools/versions');
  let updating = $state('');
  const sites = $derived.by(() => {
    const all = new Map<string, { name: string; count: number; failed: number; ms: number }>();
    for (const s of page.data?.sites ?? []) {
      const have = all.get(s.name) ?? { name: s.name, count: 0, failed: 0, ms: 0 };
      all.set(s.name, { ...have, count: have.count + s.count, failed: have.failed + s.failed, ms: have.ms + s.totalMs });
    }
    return [...all.values()].sort((a, b) => b.count - a.count);
  });
  const site = (file: string) => ({ 'cookies-active.txt': 'Semua situs (aktif)', 'cookies.txt': 'Semua situs' })[file] ?? file.replace('-cookies.txt', '');

  async function update(name: string) {
    let text = '';
    await act({ title: `Perbarui ${name}?`, detail: 'Unduhan yang sedang jalan tidak terganggu. Versi lama tetap dipakai kalau pembaruan gagal.', label: 'Perbarui', done: 'Pemeriksaan selesai.', run: async (o) => {
      updating = name;
      try {
        const r = await send<{ updated: boolean; version: string; skipped: boolean }>('POST', `/tools/${name}/update`, undefined, o);
        text = r.updated ? `Sekarang versi ${r.version}.` : '';
      } finally { updating = ''; }
    } });
    if (text) await page.reload();
    await versions.reload();
  }
  async function replace(name: string, form: FormData, file: string) {
    await act({ title: `Ganti cookie ${site(name)}?`, detail: `Isi ${file} menggantikan yang lama. Setelah tersimpan, isinya tidak bisa dilihat lagi dari panel.`, label: 'Ganti', done: 'Cookie diganti.', run: (o) => send('PUT', `/cookies/${name}`, form, o) });
    await page.reload();
  }
  async function drop(name: string) {
    await act({ title: `Hapus cookie ${site(name)}?`, detail: 'Unduhan yang butuh login di situs ini akan gagal sampai ada cookie baru.', label: 'Hapus', word: 'HAPUS', done: 'Cookie dihapus.', run: (o) => send('DELETE', `/cookies/${name}`, undefined, o) });
    await page.reload();
  }
</script>

<Page title="Unduhan" back="/sistem">
  <Load from={page} rows={8}>
    {#snippet children(d)}
      <section aria-labelledby="alat">
        <h2 id="alat" class="mb-2">Program</h2>
        <ul class="rows num">
          {#each d.tools as t (t.name)}
            <li class="row flex-wrap"><span class="min-w-0 grow">{t.name}<span class="block text-soft">{versions.data ? versions.data[t.name] || 'Versi tidak terbaca' : versions.error ? versions.error.message : 'Memeriksa versi…'}{t.changed ? `, dipasang ${when(t.changed)}` : ''}</span></span>
              <button class="btn" disabled={!!updating} onclick={() => update(t.name)}>{updating === t.name ? 'Memperbarui…' : 'Perbarui'}</button></li>
          {/each}
        </ul>
      </section>

      <section class="mt-8" aria-labelledby="situs">
        <h2 id="situs" class="mb-2">Hasil per situs, {d.days} hari</h2>
        {#if sites.length}
          <ul class="rows num">
            {#each sites as s (s.name)}
              <li class="row"><span class="min-w-0 grow"><span class="block capitalize">{s.name}</span><span class="block text-soft">{number(s.count)} tautan, rata-rata {took(Math.round(s.ms / s.count))}</span></span>
                <span class="text-right {s.failed / s.count > 0.3 ? 'font-semibold text-bad' : ''}">{Math.round((1 - s.failed / s.count) * 100)}% berhasil<span class="block font-normal text-soft">{number(s.failed)} gagal</span></span></li>
            {/each}
          </ul>
        {:else}<p class="text-soft">Belum ada unduhan yang tercatat sejak panel dipasang.</p>{/if}
      </section>

      <section class="mt-8" aria-labelledby="cookie">
        <h2 id="cookie">Cookie</h2>
        <p class="mb-3 text-soft">Pakai ekspor format Netscape (cookies.txt). Isinya tidak pernah ditampilkan.</p>
        <ul class="rows num">
          {#each d.cookies as c (c.name)}
            <li class="row flex-wrap"><span class="min-w-0 grow basis-40"><span class="block capitalize">{site(c.name)}</span><span class="block text-soft">{#if c.exists}{number(c.rows)} baris, <span class={Date.now() - c.changed > month ? 'text-warn' : ''}>umur {span(Date.now() - c.changed)}</span>{:else}Belum ada{/if}</span></span>
              <FileButton label={c.exists ? 'Ganti' : 'Unggah'} accept=".txt,text/plain" onfile={(form, file) => replace(c.name, form, file)} />
              {#if c.exists}<button class="btn btn-bad" onclick={() => drop(c.name)}>Hapus</button>{/if}</li>
          {/each}
        </ul>
      </section>
    {/snippet}
  </Load>
</Page>
