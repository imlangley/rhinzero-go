<script lang="ts">
  import { resource } from '../../lib/resource.svelte.ts';
  import type { EnvSetting } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  const page = resource<EnvSetting[]>(() => '/env');
  let find = $state('');
  const shown = $derived(page.data?.filter((e) => e.name.toLowerCase().includes(find.trim().toLowerCase())) ?? []);
  const groups = $derived([...new Set(shown.map((e) => e.group))]);
</script>

<Page title="Setelan server" back="/sistem" lead="Isi .env. Hanya bisa dilihat di sini, diubah lewat SSH, dan berlaku setelah bot restart. Password, kunci, nomor, dan alamat hanya ditandai ada atau belum.">
  <Load from={page} rows={10}>
    {#snippet children()}
      <input class="field mb-4" type="search" aria-label="Cari nama setelan" placeholder="Cari nama setelan" bind:value={find} />
      {#each groups as g (g)}
        <section class="mb-8" aria-label={g}>
          <h2 class="mb-2">{g}</h2>
          <dl class="rows">
            {#each shown.filter((e) => e.group === g) as e (e.name)}
              <div class="row flex-wrap gap-y-0"><dt class="min-w-0 grow font-mono text-[0.8125rem] wrap-break-word">{e.name}</dt><dd class="min-w-0 wrap-break-word {e.set ? '' : 'text-soft'}">{e.set ? (e.hidden ? 'Terisi' : e.value) : 'Kosong'}</dd></div>
            {/each}
          </dl>
        </section>
      {/each}
      {#if !shown.length}<p class="text-soft">Tidak ada setelan dengan nama itu.</p>{/if}
    {/snippet}
  </Load>
</Page>
