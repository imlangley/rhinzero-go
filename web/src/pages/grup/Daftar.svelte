<script lang="ts">
  import { send, type CallOptions } from '../../lib/api.ts';
  import { byName, number } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param } from '../../lib/router.svelte.ts';
  import type { Group, Result } from '../../lib/types.ts';
  import Avatar from '../../ui/Avatar.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Pick from '../../ui/Pick.svelte';
  import Results from '../../ui/Results.svelte';
  import Search from '../../ui/Search.svelte';
  import Sheet from '../../ui/Sheet.svelte';
  import { features } from './features.ts';

  const groups = resource<Group[]>(() => '/groups');
  let picking = $state(false);
  let picked = $state<string[]>([]);
  let open = $state(false);
  let feature = $state('ai');
  let turnOn = $state(true);
  let results = $state<Result[]>([]);
  let copyOpen = $state(false);
  let source = $state('');
  let parts = $state<string[]>([]);
  const allParts: [string, string][] = [['features', 'Semua fitur nyala dan mati, termasuk antitautan'], ['notices', 'Teks sambutan dan perpisahan'], ['words', 'Tautan terlarang dan kata kasar'], ['commands', 'Perintah yang dimatikan']];
  let joinOpen = $state(false);
  let link = $state('');

  const shown = $derived.by(() => {
    const q = param('q').toLowerCase();
    const show = param('tampil');
    const list = (groups.data ?? []).filter((g) => (!q || g.name.toLowerCase().includes(q)) && (!show || (show === 'admin' ? g.botAdmin : show === 'bukan' ? !g.botAdmin : show === 'ai' ? g.ai : g.messages === 0)));
    return param('urut') === 'ramai' ? list.toSorted((a, b) => b.messages - a.messages) : param('urut') === 'besar' ? list.toSorted((a, b) => b.members - a.members) : list.toSorted(byName);
  });
  const allPicked = $derived(shown.length > 0 && shown.every((g) => picked.includes(g.id)));

  function stop() {
    picking = false;
    picked = [];
  }
  const saveBulk = async (o: CallOptions) => {
    results = await send<Result[]>('POST', '/groups/bulk', { ids: picked, key: feature, value: turnOn ? 'on' : 'off' }, o);
  };
  const copy = async (o: CallOptions) => {
    results = await send<Result[]>('POST', '/groups/copy', { from: source, ids: picked.filter((id) => id !== source), parts }, o);
  };
</script>

<Page title="Grup" wide>
  {#snippet tools()}
    <button class="btn" onclick={() => { link = ''; joinOpen = true; }}>Gabung grup</button>
    <button class="btn" onclick={() => (picking ? stop() : (picking = true))}>{picking ? 'Selesai memilih' : 'Pilih banyak'}</button>
  {/snippet}
  <div class="mb-4 flex flex-col gap-2 lg:flex-row">
    <Search label="Cari nama grup" />
    <div class="flex flex-wrap gap-2 lg:flex-nowrap">
      <Pick label="Tampilkan" name="tampil" options={[['', 'Semua grup'], ['admin', 'Bot jadi admin'], ['bukan', 'Bot bukan admin'], ['ai', 'AI otomatis nyala'], ['sepi', 'Sepi 7 hari']]} />
      <Pick label="Urutkan" name="urut" options={[['', 'Nama'], ['ramai', 'Paling ramai'], ['besar', 'Paling banyak anggota']]} />
    </div>
  </div>
  <Results bind:list={results} what="grup" />
  <Load from={groups} rows={10}>
    {#snippet children()}
      <div class="mb-2 flex min-h-11 flex-wrap items-center gap-x-4 gap-y-2">
        <p class="num grow text-soft">{picking ? `${picked.length} dipilih` : `${number(shown.length)} grup`}</p>
        {#if picking}
          <label class="flex min-h-11 items-center gap-2"><input type="checkbox" class="size-5" checked={allPicked} onchange={() => (picked = allPicked ? [] : shown.map((g) => g.id))} />Semua yang tampil</label>
          <button class="btn btn-main" disabled={!picked.length} onclick={() => (open = true)}>Ubah fitur</button>
          <button class="btn" disabled={!picked.length} onclick={() => { source = ''; parts = ['features']; copyOpen = true; }}>Salin dari grup lain</button>
        {/if}
      </div>
      {#if shown.length}
        <ul class="rows num">
          {#each shown as g (g.id)}
            {#snippet row()}
              <Avatar name={g.name} group /><span class="min-w-0 grow"><span class="block truncate font-medium">{g.name || 'Tanpa nama'}</span>
                <span class="block text-soft">{number(g.members)} anggota, {number(g.messages)} pesan 7 hari</span></span>
              {#if g.ai}<span class="tag">AI</span>{/if}
              {#if !g.botAdmin}<span class="tag max-sm:hidden">bukan admin</span>{/if}
              <span class="w-16 text-right text-soft max-md:hidden">{g.on.length} fitur</span>
            {/snippet}
            <li>{#if picking}<label class="row cursor-pointer"><input type="checkbox" class="size-5" value={g.id} bind:group={picked} />{@render row()}</label>{:else}<a class="row" href="/grup/{g.id}">{@render row()}</a>{/if}</li>
          {/each}
        </ul>
      {:else}<p class="note">Tidak ada grup yang cocok.</p>{/if}
    {/snippet}
  </Load>

  <Sheet title="Ubah fitur di {picked.length} grup" label={turnOn ? 'Nyalakan' : 'Matikan'} done="Selesai. Hasil per grup ada di atas daftar." bind:open run={saveBulk} onsaved={() => { stop(); void groups.reload(); }}>
    <label class="flex flex-col gap-1.5">Fitur<select class="field" bind:value={feature}>{#each features as [key, name] (key)}<option value={key}>{name}</option>{/each}</select></label>
    <fieldset class="flex gap-5"><legend class="sr-only">Keadaan</legend><label class="flex min-h-11 items-center gap-2"><input type="radio" class="size-5" bind:group={turnOn} value={true} />Nyala</label><label class="flex min-h-11 items-center gap-2"><input type="radio" class="size-5" bind:group={turnOn} value={false} />Mati</label></fieldset>
    <p class="text-soft">Fitur yang menghapus pesan hanya jalan di grup tempat bot jadi admin.</p>
  </Sheet>
  <Sheet title="Salin setelan ke {picked.length} grup" label="Salin" done="Selesai. Hasil per grup ada di atas daftar." bind:open={copyOpen} ready={!!source && parts.length > 0 && picked.some((id) => id !== source)} run={copy} onsaved={() => { stop(); void groups.reload(); }}>
    <label class="flex flex-col gap-1.5">Contoh dari grup<select class="field" bind:value={source}><option value="" disabled>Pilih grup</option>{#each (groups.data ?? []).toSorted(byName) as g (g.id)}<option value={g.id}>{g.name || 'Tanpa nama'}</option>{/each}</select></label>
    <fieldset><legend class="mb-1">Yang disalin</legend>{#each allParts as [value, label] (value)}<label class="flex min-h-11 items-center gap-2.5"><input type="checkbox" class="size-5 shrink-0" {value} bind:group={parts} />{label}</label>{/each}</fieldset>
    <p class="text-soft">Setelan lama di grup tujuan diganti dan tidak bisa diurungkan sekaligus. Daftar hitam anggota dan jadwal tidak ikut disalin.</p>
  </Sheet>
  <Sheet title="Gabung grup" label="Gabung" done="Undangan diterima." bind:open={joinOpen} ready={link.includes('chat.whatsapp.com/')} run={(o) => send('POST', '/groups/join', { link }, o)} onsaved={groups.reload}>
    <label class="flex flex-col gap-1.5">Tautan undangan<input class="field" type="url" bind:value={link} placeholder="https://chat.whatsapp.com/…" autocomplete="off" /></label>
  </Sheet>
</Page>
