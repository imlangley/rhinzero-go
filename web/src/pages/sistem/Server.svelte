<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { EnvSetting } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Restart from '../../ui/Restart.svelte';
  import Sheet from '../../ui/Sheet.svelte';

  const page = resource<EnvSetting[]>(() => '/env');
  let find = $state('');
  const shown = $derived(page.data?.filter((e) => e.name.toLowerCase().includes(find.trim().toLowerCase())) ?? []);
  const waiting = $derived(page.data?.filter((e) => e.waiting).length ?? 0);

  let item = $state.raw<EnvSetting>();
  let editing = $state(false);
  let value = $state<string | number>('');
  function edit(e: EnvSetting) {
    item = e;
    value = e.own || e.value || (e.rule?.options?.[0] ?? '');
    editing = true;
  }
  const save = (e: EnvSetting, to: string) => (o: object) => send('PUT', `/env/${e.name}`, { value: to }, o);
  async function reset(e: EnvSetting) {
    editing = false;
    await act({ label: 'Kembalikan', done: `${e.name} ikut .env lagi setelah restart.`, run: save(e, '') });
    await page.reload();
  }
</script>

{#snippet settings(list: EnvSetting[])}
      {#each [...new Set(list.map((e) => e.group))] as g (g)}
        <section class="mb-8" aria-label={g}>
          <h2 class="mb-2">{g}</h2>
          <ul class="rows">
            {#each list.filter((e) => e.group === g) as e (e.name)}
              <li class="row"><div class="min-w-0 grow"><span class="block font-mono text-[0.8125rem] wrap-break-word">{e.name}</span>
                  <span class="block wrap-break-word {e.set ? '' : 'text-soft'}">{e.set ? (e.hidden ? 'Terisi' : e.value) : 'Kosong'}</span>
                  {#if e.waiting}<span class="block text-soft wrap-break-word">Setelah restart: {e.own || e.fromFile || 'kosong'}</span>{/if}</div>
                {#if e.own}<span class="tag">dari panel</span>{/if}
                {#if e.rule}<button class="btn" aria-label="Ubah {e.name}" onclick={() => edit(e)}>Ubah</button>{/if}</li>
            {/each}
          </ul>
        </section>
      {/each}
{/snippet}

<Page title="Setelan server" back="/sistem" lead="Berlaku setelah bot restart. File .env sendiri tidak ikut berubah. Password, kunci, nomor, dan alamat hanya ditandai ada atau belum.">
  <Load from={page} rows={10}>
    {#snippet children()}
      {#if waiting}<div class="note mb-4 flex flex-wrap items-center justify-between gap-3"><p>{waiting} perubahan menunggu restart.</p><Restart onback={page.reload} /></div>{/if}
      <input class="field mb-4" type="search" aria-label="Cari nama setelan" placeholder="Cari nama setelan" bind:value={find} />
      {@render settings(shown.filter((e) => e.rule))}
      {#if shown.some((e) => !e.rule)}<details open={!!find.trim()}><summary class="mb-2 min-h-11 py-2.5 font-medium text-accent">Yang hanya bisa dilihat, diubah lewat SSH</summary>{@render settings(shown.filter((e) => !e.rule))}</details>{/if}
      {#if !shown.length}<p class="text-soft">Tidak ada setelan dengan nama itu.</p>{/if}
    {/snippet}
  </Load>
</Page>

{#if item}
  <Sheet title={item.name} label="Simpan" done="Tersimpan, berlaku setelah restart." bind:open={editing} ready={String(value ?? '').trim() !== ''} run={(o) => save(item!, String(value).trim())(o)} onsaved={page.reload}>
    <label class="flex flex-col gap-1.5">{item.rule?.options ? 'Pilihan' : item.rule?.max ? `Angka ${number(item.rule.min ?? 0)} sampai ${number(item.rule.max)}` : 'Nama model'}
      {#if item.rule?.options}<select class="field" bind:value>{#each item.rule.options as o (o)}<option value={o}>{({ true: 'Nyala', false: 'Mati', 1: 'Nyala', 0: 'Mati' } as Record<string, string>)[o] ?? o}</option>{/each}</select>
      {:else if item.rule?.max}<input class="field num" type="number" inputmode="numeric" min={item.rule.min ?? 0} max={item.rule.max} step="1" bind:value />
      {:else}<input class="field font-mono" bind:value maxlength="120" autocomplete="off" autocapitalize="off" spellcheck="false" />{/if}</label>
    <p class="text-soft wrap-break-word">Di .env: {item.fromFile || 'kosong'}</p>
    {#if item.own}<button type="button" class="btn self-start" onclick={() => reset(item!)}>Ikut .env lagi</button>{/if}
  </Sheet>
{/if}
