<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number, span, took, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param } from '../../lib/router.svelte.ts';
  import type { Command } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Pick from '../../ui/Pick.svelte';
  import Search from '../../ui/Search.svelte';
  import Sheet from '../../ui/Sheet.svelte';

  const all = resource<Command[]>(() => '/commands');
  let target = $state<Command>();
  let open = $state(false);
  let reason = $state('');
  let hours = $state(24);
  let owner = $state(false);

  const shown = $derived.by(() => {
    const q = param('q').toLowerCase();
    const show = param('tampil');
    const list = (all.data ?? []).filter((c) => (!q || [c.name, c.about, ...(c.aliases ?? [])].some((t) => t.toLowerCase().includes(q)))
      && (!show || (show === 'mati' ? c.off : show === 'gagal' ? c.failed : c.who === show)));
    const order = param('urut');
    return order === 'pakai' ? list.toSorted((a, b) => b.runs - a.runs) : order === 'gagal' ? list.toSorted((a, b) => b.failed - a.failed) : order === 'lama' ? list.toSorted((a, b) => b.averageMs - a.averageMs) : list;
  });
  const who = { all: '', admin: 'admin', owner: 'owner' };

  async function turnOn(c: Command) {
    await act({ label: 'Nyalakan', done: `${c.name} nyala lagi.`, run: (o) => send('POST', `/commands/${c.name}/on`, undefined, o) });
    await all.reload();
  }
</script>

<Page title="Perintah" back="/sistem" lead="Angka pemakaian dari 7 hari terakhir. Perintah yang dimatikan tidak memotong kredit." wide>
  <div class="mb-4 flex flex-col gap-2 lg:flex-row">
    <Search label="Cari perintah" />
    <div class="flex flex-wrap gap-2 lg:flex-nowrap">
      <Pick label="Tampilkan" name="tampil" options={[['', 'Semua'], ['mati', 'Dimatikan'], ['gagal', 'Pernah gagal'], ['admin', 'Khusus admin'], ['owner', 'Khusus owner']]} />
      <Pick label="Urutkan" name="urut" options={[['', 'Nama'], ['pakai', 'Paling dipakai'], ['gagal', 'Paling gagal'], ['lama', 'Paling lama']]} />
    </div>
  </div>
  <Load from={all} rows={10}>
    {#snippet children()}
      <p class="num mb-2 text-soft">{number(shown.length)} perintah</p>
      {#if shown.length}
        <ul class="rows num">
          {#each shown as c (c.name)}
            <li class="row flex-wrap gap-y-1 lg:grid lg:grid-cols-[minmax(0,1fr)_6rem_11rem_8rem]">
              <span class="min-w-0 grow basis-60"><span class="font-medium">{c.name}</span>{#if who[c.who]}<span class="tag ml-2">{who[c.who]}</span>{/if}{#if c.off}<span class="tag tag-bad ml-2">mati{c.off.forOwner ? ' untuk semua' : ''}{c.off.expiresAt ? ` sampai ${when(c.off.expiresAt)}` : ''}</span>{/if}
                <span class="block text-soft wrap-break-word">{c.off ? c.off.reason : c.about}</span></span>
              <span class="text-soft">{c.cost ? `${c.cost} kredit` : 'gratis'}</span>
              <span class="grow text-soft">{#if c.runs}{number(c.runs)} kali, {took(c.averageMs)}{#if c.failed}<span class="block text-bad">{number(c.failed)} gagal</span>{/if}{:else}belum dipakai{/if}</span>
              <span class="text-right">{#if c.who !== 'owner'}{#if c.off}<button class="btn" onclick={() => turnOn(c)}>Nyalakan</button>{:else}<button class="btn" onclick={() => { target = c; reason = ''; hours = 24; owner = false; open = true; }}>Matikan</button>{/if}{/if}</span>
            </li>
          {/each}
        </ul>
      {:else}<p class="note">Tidak ada perintah yang cocok.</p>{/if}
    {/snippet}
  </Load>
  <Sheet title="Matikan {target?.name} di semua chat?" label="Matikan" danger done="Perintah dimatikan." bind:open ready={!!reason.trim()} run={(o) => send('POST', `/commands/${target?.name}/off`, { reason, hours, owner }, o)} onsaved={all.reload}>
    <label class="flex flex-col gap-1.5">Alasan, dibaca user<input class="field" bind:value={reason} maxlength="200" placeholder="penyedianya lagi gangguan" required /></label>
    <label class="flex flex-col gap-1.5">Lama<select class="field" bind:value={hours}>{#each [1, 6, 24, 72, 168] as h (h)}<option value={h}>{span(h * 3_600_000)}</option>{/each}<option value={0}>Sampai dinyalakan lagi</option></select></label>
    <label class="flex min-h-11 items-center gap-2.5"><input type="checkbox" class="size-5" bind:checked={owner} />Matikan juga untuk owner</label>
    <p class="text-soft">{owner ? 'Tidak ada yang bisa memakainya, termasuk kamu.' : 'Semua orang kena, termasuk admin grup. Kamu sebagai owner tetap bisa memakainya.'}</p>
  </Sheet>
</Page>
