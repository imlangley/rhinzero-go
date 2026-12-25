<script lang="ts">
  import { get, query } from '../lib/api.ts';
  import { go } from '../lib/router.svelte.ts';
  import type { Command, Group, Settings, User } from '../lib/types.ts';
  import { menu } from '../pages/sistem/menu.ts';
  import Icon from './Icon.svelte';

  // Quick search over pages, settings, commands, groups and users.
  interface Hit { kind: string; name: string; about?: string; to: string; spot?: string }
  let dialog = $state<HTMLDialogElement>();
  let list = $state<HTMLElement>();
  let text = $state('');
  let known = $state.raw<Hit[]>([]);
  let people = $state.raw<Hit[]>([]);
  let timer = 0;

  const pages: Hit[] = [
    ...[['Beranda', '/'], ['User', '/user'], ['Riwayat kredit', '/user/kredit'], ['Grup', '/grup'], ['Stiker', '/konten'], ['Balasan otomatis', '/konten?bagian=balasan'], ['Kata terlarang', '/konten?bagian=kata'], ['Audio sambutan', '/konten?bagian=audio'], ['Menu bot', '/konten?bagian=menu'], ['Siaran', '/siaran'], ['Draf dan jadwal siaran', '/siaran?bagian=simpanan'], ['Jadwal', '/jadwal'], ['Laporan', '/laporan'], ['Stiker kembar', '/konten?jenis=kembar'], ['AI', '/ai'], ['Ingatan AI per chat', '/ai/ingatan']].map(([name, to]) => ({ kind: 'Halaman', name: name!, to: to! })),
    ...menu.map((m) => ({ kind: 'Halaman', name: m.name, about: m.about, to: m.path })),
  ];
  const hits = $derived.by(() => {
    const q = text.trim().toLowerCase();
    if (!q) return pages.slice(0, 8);
    const rank = (h: Hit) => (h.name.toLowerCase().startsWith(q) ? 0 : 1);
    const found = [...pages, ...known].filter((h) => h.name.toLowerCase().includes(q)).sort((a, b) => rank(a) - rank(b));
    return [...found.slice(0, 12), ...people];
  });

  export function open() {
    text = '';
    people = [];
    dialog?.showModal();
    // A list that fails to load only leaves its own hits out.
    const part = (load: Promise<Hit[]>) => load.catch(() => [] as Hit[]);
    void Promise.all([
      part(get<Settings>('/settings').then((s) => s.settings.map((x) => ({ kind: 'Setelan', name: x.label, about: x.group, to: x.group === 'AI' ? '/ai' : x.group === 'Peringatan' ? '/sistem/kesehatan' : '/sistem/setelan', spot: 's-' + x.key })))),
      part(get<Command[]>('/commands').then((c) => c.map((x) => ({ kind: 'Perintah', name: '.' + x.name, about: x.about, to: '/sistem/perintah' + query({ q: x.name }) })))),
      part(get<Group[]>('/groups').then((g) => g.map((x) => ({ kind: 'Grup', name: x.name || 'Tanpa nama', to: '/grup/' + x.id })))),
    ]).then((all) => (known = all.flat()));
  }
  function typed() {
    clearTimeout(timer);
    people = [];
    const q = text.trim();
    if (q.length < 2) return;
    timer = setTimeout(() => {
      get<{ list: User[] }>('/users' + query({ q })).then((u) => { if (q === text.trim()) people = u.list.slice(0, 6).map((x) => ({ kind: 'User', name: x.name || x.number, about: x.number, to: '/user/' + x.id })); }, () => {});
    }, 250);
  }
  function pick(h: Hit) {
    dialog?.close();
    go(h.to);
    if (!h.spot) return;
    const until = Date.now() + 4000;
    const look = () => {
      const at = document.getElementById(h.spot!);
      if (at) { at.scrollIntoView({ block: 'center' }); at.focus(); } else if (Date.now() < until) setTimeout(look, 100);
    };
    look();
  }
  function keys(e: KeyboardEvent) {
    const step = { ArrowDown: 1, ArrowUp: -1 }[e.key];
    if (!step) return;
    e.preventDefault();
    const all = [...(list?.querySelectorAll('button') ?? [])];
    all[(all.indexOf(document.activeElement as HTMLButtonElement) + step + all.length) % all.length]?.focus();
  }
</script>

<svelte:window onkeydown={(e) => { if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); if (!dialog?.open) open(); } }} />

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -- arrow keys only add to Tab -->
<dialog bind:this={dialog} class="mt-[12vh] mb-auto w-[min(36rem,calc(100vw-1.5rem))] rounded-lg border border-line bg-raised p-0 text-ink shadow-[0_12px_32px_-8px_rgb(0_0_0/0.35)] backdrop:bg-black/45" aria-label="Cari cepat" onkeydown={keys}>
  <form class="flex items-center gap-2 border-b border-line p-2" onsubmit={(e) => { e.preventDefault(); if (hits[0]) pick(hits[0]); }}>
    <span class="pl-2 text-soft"><Icon name="search" /></span>
    <input class="min-h-11 min-w-0 grow bg-transparent text-base outline-none placeholder:text-soft" type="search" aria-label="Cari halaman, user, grup, perintah, atau setelan" placeholder="Cari user, grup, perintah, setelan" bind:value={text} oninput={typed} autocomplete="off" spellcheck="false" />
    <button type="button" class="btn btn-quiet btn-icon" aria-label="Tutup" onclick={() => dialog?.close()}><Icon name="close" /></button>
  </form>
  <ul bind:this={list} class="max-h-[55vh] overflow-y-auto p-2">
    {#each hits as h (h.kind + h.to + h.name)}
      <li><button class="flex min-h-11 w-full items-center gap-3 rounded-md px-3 py-1.5 text-left hover:bg-sunken focus-visible:bg-tint" onclick={() => pick(h)}><span class="min-w-0 grow"><span class="block truncate">{h.name}</span>{#if h.about}<span class="block truncate text-soft">{h.about}</span>{/if}</span><span class="shrink-0 text-soft">{h.kind}</span></button></li>
    {:else}
      <li class="px-3 py-4 text-soft">Tidak ada yang cocok.</li>
    {/each}
  </ul>
</dialog>
