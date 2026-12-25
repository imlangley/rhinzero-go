<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { Member } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Search from '../../ui/Search.svelte';
  import Sheet from '../../ui/Sheet.svelte';

  let { id, name, botAdmin }: { id: string; name: string; botAdmin: boolean } = $props();
  const members = resource<Member[]>(() => `/groups/${id}/members`);
  let text = $state('');
  let limit = $state(50);
  let addOpen = $state(false);
  let phone = $state('');
  let chosen = $state<Member>();
  let menuOpen = $state(false);

  const shown = $derived((members.data ?? []).filter((m) => !text || (m.name + ' ' + m.number).toLowerCase().includes(text.toLowerCase())));
  const who = (m: Member) => m.name || m.number;

  async function run(m: Member, action: string, a: { title?: string; detail?: string; label: string; danger?: boolean; done: string }) {
    menuOpen = false;
    await act({ ...a, run: (o) => send('POST', `/groups/${id}/members/${m.id}/${action}`, undefined, o) });
    await members.reload();
  }
</script>

<div class="mb-3 flex gap-2"><Search label="Cari anggota" value={text} onsearch={(t) => (text = t)} /><button class="btn" disabled={!botAdmin} onclick={() => { phone = ''; addOpen = true; }}>Tambah</button></div>
<Load from={members} rows={8}>
  {#snippet children()}
    <ul class="rows num">
      {#each shown.slice(0, limit) as m (m.id)}
        <li class="row"><a class="min-w-0 grow text-ink no-underline hover:underline" href="/user/{m.id}"><span class="block truncate font-medium">{who(m)}{#if m.self} (bot){/if}</span>
            <span class="block text-soft">{m.gone ? 'sudah keluar' : `${number(m.messages)} pesan${m.lastSeen ? `, terakhir ${when(m.lastSeen)}` : ''}`}</span></a>
          {#if m.owner}<span class="tag">owner</span>{:else if m.admin}<span class="tag">admin</span>{/if}
          {#if m.warnings}<span class="tag tag-warn">{m.warnings} dari 3</span>{/if}
          {#if m.blacklisted}<span class="tag tag-bad">daftar hitam</span>{/if}
          {#if !m.self && !m.owner}<button class="btn" aria-label="Atur {who(m)}" onclick={() => { chosen = m; menuOpen = true; }}>Atur</button>{/if}</li>
      {:else}<li class="py-3 text-soft">Tidak ada anggota yang cocok.</li>{/each}
    </ul>
    {#if shown.length > limit}<button class="btn mt-4 w-full" onclick={() => (limit += 200)}>Tampilkan lebih banyak, sisa {number(shown.length - limit)}</button>{/if}
  {/snippet}
</Load>

<Sheet title="Tambah anggota ke {name}" label="Tambah" done="Anggota ditambah." bind:open={addOpen} ready={phone.trim().length > 7} run={(o) => send('POST', `/groups/${id}/members`, { number: phone }, o)} onsaved={members.reload}>
  <label class="flex flex-col gap-1.5">Nomor<input class="field num" type="tel" bind:value={phone} placeholder="628xxxxxxxxxx" autocomplete="off" /></label>
</Sheet>

<dialog class="w-[min(24rem,calc(100vw-2rem))] rounded-lg border border-line bg-raised p-0 text-ink shadow-[0_12px_32px_-8px_rgb(0_0_0/0.35)] backdrop:bg-black/45" aria-label="Atur anggota" {@attach (d: HTMLDialogElement) => { if (menuOpen) d.showModal(); else d.close(); }} onclose={() => (menuOpen = false)}>
  {#each chosen ? [chosen] : [] as m (m.id)}
    <div class="flex flex-col p-5"><h2 class="mb-2 text-lg">{who(m)}</h2>
      {#if !m.gone && !m.admin}
        <button class="row" onclick={() => run(m, 'warn', { title: `Beri peringatan ke ${who(m)}?`, detail: 'Hanya dicatat. Bot tidak mengirim pesan ke grup.', label: 'Beri peringatan', done: 'Peringatan dicatat.' })}>Beri peringatan</button>
      {/if}
      {#if m.warnings}<button class="row" onclick={() => run(m, 'unwarn', { label: 'Kurangi', done: 'Peringatan dikurangi satu.' })}>Kurangi peringatan</button>{/if}
      {#if m.blacklisted}<button class="row" onclick={() => run(m, 'unblacklist', { label: 'Cabut', done: 'Dicabut dari daftar hitam.' })}>Cabut dari daftar hitam</button>
      {:else if !m.admin}<button class="row" onclick={() => run(m, 'blacklist', { title: `Masukkan ${who(m)} ke daftar hitam?`, detail: 'Bot menghapus setiap pesan orang ini di grup.', label: 'Masukkan', danger: true, done: 'Masuk daftar hitam.' })}>Masukkan ke daftar hitam</button>{/if}
      {#if !m.gone}
        {#if m.admin}<button class="row disabled:text-soft" disabled={!botAdmin} onclick={() => run(m, 'demote', { title: `Turunkan ${who(m)} dari admin?`, detail: `Berlaku langsung di ${name}.`, label: 'Turunkan', danger: true, done: 'Diturunkan dari admin.' })}>Turunkan dari admin</button>
        {:else}<button class="row disabled:text-soft" disabled={!botAdmin} onclick={() => run(m, 'promote', { title: `Jadikan ${who(m)} admin?`, detail: `Orang ini bisa mengatur ${name}.`, label: 'Jadikan admin', done: 'Jadi admin.' })}>Jadikan admin</button>{/if}
        <button class="row text-bad disabled:text-soft" disabled={!botAdmin} onclick={() => run(m, 'kick', { title: `Keluarkan ${who(m)}?`, detail: `Orang ini langsung keluar dari ${name}.`, label: 'Keluarkan', danger: true, done: 'Anggota dikeluarkan.' })}>Keluarkan dari grup</button>
      {/if}
      {#if !botAdmin}<p class="mt-2 text-soft">Pilihan yang mati butuh bot jadi admin.</p>{/if}
      <button class="btn mt-3 self-end" onclick={() => (menuOpen = false)}>Tutup</button></div>
  {/each}
</dialog>
