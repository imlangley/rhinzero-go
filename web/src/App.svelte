<script lang="ts">
  import type { Component } from 'svelte';
  import { say, toast } from './lib/actions.svelte.ts';
  import { get, send } from './lib/api.ts';
  import { connect, disconnect, on } from './lib/live.svelte.ts';
  import { followLink, route } from './lib/router.svelte.ts';
  import { session } from './lib/session.svelte.ts';
  import Beranda from './pages/Beranda.svelte';
  import Masuk from './pages/Masuk.svelte';
  import Cari from './ui/Cari.svelte';
  import Icon, { type IconName } from './ui/Icon.svelte';
  import Overlays from './ui/Overlays.svelte';

  // Pages differ in whether they take an id, which a plain Component cannot say.
  type Loader = () => Promise<{ default: Component<any> }>;
  // The first match wins; its group is the id the page gets.
  const pages: [RegExp, Loader][] = [
    [/^\/user$/, () => import('./pages/user/Daftar.svelte')],
    [/^\/user\/kredit$/, () => import('./pages/user/Kredit.svelte')],
    [/^\/user\/([\w-]+)$/, () => import('./pages/user/Detail.svelte')],
    [/^\/user\/([\w-]+)\/ingatan$/, () => import('./pages/user/Ingatan.svelte')],
    [/^\/user\/([\w-]+)\/pengingat$/, () => import('./pages/user/Pengingat.svelte')],
    [/^\/grup$/, () => import('./pages/grup/Daftar.svelte')],
    [/^\/grup\/([\w-]+)$/, () => import('./pages/grup/Detail.svelte')],
    [/^\/ai$/, () => import('./pages/ai/Ai.svelte')],
    [/^\/ai\/ingatan$/, () => import('./pages/ai/Chat.svelte')],
    [/^\/ai\/chat\/([\w-]+)$/, () => import('./pages/ai/Obrolan.svelte')],
    [/^\/ai\/rekaman\/([\w-]+)$/, () => import('./pages/ai/Rekaman.svelte')],
    [/^\/chat$/, () => import('./pages/Chat.svelte')],
    [/^\/chat\/([\w-]+)$/, () => import('./pages/Chat.svelte')],
    [/^\/konten$/, () => import('./pages/konten/Konten.svelte')],
    [/^\/siaran$/, () => import('./pages/siaran/Siaran.svelte')],
    [/^\/laporan$/, () => import('./pages/Laporan.svelte')],
    [/^\/jadwal$/, () => import('./pages/Jadwal.svelte')],
    [/^\/lainnya$/, () => import('./pages/Lainnya.svelte')],
    [/^\/sistem$/, () => import('./pages/sistem/Sistem.svelte')],
    [/^\/sistem\/whatsapp$/, () => import('./pages/sistem/Whatsapp.svelte')],
    [/^\/sistem\/kesehatan$/, () => import('./pages/sistem/Kesehatan.svelte')],
    [/^\/sistem\/setelan$/, () => import('./pages/sistem/Setelan.svelte')],
    [/^\/sistem\/perintah$/, () => import('./pages/sistem/Perintah.svelte')],
    [/^\/sistem\/antrean$/, () => import('./pages/sistem/Antrean.svelte')],
    [/^\/sistem\/unduhan$/, () => import('./pages/sistem/Unduhan.svelte')],
    [/^\/sistem\/penyimpanan$/, () => import('./pages/sistem/Penyimpanan.svelte')],
    [/^\/sistem\/server$/, () => import('./pages/sistem/Server.svelte')],
    [/^\/sistem\/log$/, () => import('./pages/sistem/Log.svelte')],
    [/^\/sistem\/catatan$/, () => import('./pages/sistem/Catatan.svelte')],
    [/^\/sistem\/perangkat$/, () => import('./pages/sistem/Perangkat.svelte')],
    [/^\/sistem\/tentang$/, () => import('./pages/sistem/Tentang.svelte')],
  ];
  // A phone bar fits five; the rest sits behind Lainnya there.
  const menu: { path: string; name: string; icon: IconName; only?: 'phone' | 'wide'; gap?: boolean }[] = [
    { path: '/', name: 'Beranda', icon: 'home' },
    { path: '/laporan', name: 'Laporan', icon: 'chart', only: 'wide' },
    { path: '/chat', name: 'Chat', icon: 'chat', gap: true },
    { path: '/user', name: 'User', icon: 'user' },
    { path: '/grup', name: 'Grup', icon: 'group' },
    { path: '/konten', name: 'Konten', icon: 'content', only: 'wide', gap: true },
    { path: '/siaran', name: 'Siaran', icon: 'cast', only: 'wide' },
    { path: '/jadwal', name: 'Jadwal', icon: 'wait', only: 'wide' },
    { path: '/ai', name: 'AI', icon: 'ai', only: 'wide', gap: true },
    { path: '/sistem', name: 'Sistem', icon: 'system', only: 'wide' },
    { path: '/lainnya', name: 'Lainnya', icon: 'more', only: 'phone' },
  ];
  let search = $state<ReturnType<typeof Cari>>();

  const match = $derived.by(() => {
    for (const [pattern, load] of pages) {
      const m = pattern.exec(route.path);
      if (m) return { load, id: m[1] };
    }
    return null;
  });
  const active = (path: string) => (path === '/' ? route.path === '/' : path === '/lainnya' ? /^\/(lainnya|konten|siaran|jadwal|laporan|ai|sistem)/.test(route.path) : route.path.startsWith(path));

  $effect(() => {
    if (session.state !== 'unknown') return;
    // A server that is down still shows the panel, with its own error.
    get('/session').then(() => (session.state = 'in'), (err) => { if (err?.code !== 'signed_out') { toast(say(err), { bad: true }); session.state = 'in'; } });
  });
  $effect(() => {
    if (session.state !== 'in') return;
    // The live stream holds one of the few connections a browser gives a site, so a hidden tab lets go of it.
    const seen = () => (document.hidden ? disconnect() : connect());
    seen();
    document.addEventListener('visibilitychange', seen);
    const off = on('signed_out', () => (session.state = 'out'));
    return () => { off(); document.removeEventListener('visibilitychange', seen); disconnect(); };
  });

  async function signOut() {
    try {
      await send('DELETE', '/session');
      session.state = 'out';
    } catch (err) {
      toast(say(err), { bad: true });
    }
  }
</script>

<svelte:document onclick={followLink} />

{#if session.state === 'out'}
  <Masuk />
{:else if session.state === 'in'}
  <a href="#isi" class="btn sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-30" target="_self">Lewati menu</a>
  <div class="lg:grid lg:grid-cols-[13rem_1fr]">
    <nav aria-label="Menu utama" class="fixed inset-x-3 bottom-[max(0.75rem,env(safe-area-inset-bottom))] z-10 rounded-full bg-raised p-1 shadow-[0_8px_28px_-6px_rgb(0_0_0/0.35)] sm:max-lg:mx-auto sm:max-lg:max-w-md lg:sticky lg:inset-auto lg:top-0 lg:flex lg:h-dvh lg:flex-col lg:rounded-none lg:bg-transparent lg:px-3 lg:py-5 lg:shadow-none">
      <p class="mb-4 hidden px-3 text-xl font-bold tracking-tight lg:block">Rhinzero</p>
      <button class="mb-3 hidden min-h-11 items-center gap-3 rounded-full bg-fill px-3.5 text-soft hover:bg-fillmore hover:text-ink lg:flex" onclick={() => search?.open()}><Icon name="search" /><span class="grow text-left">Cari</span><kbd class="font-sans text-[0.8125rem]">Ctrl K</kbd></button>
      <ul class="flex justify-around lg:flex-col lg:gap-0.5">
        {#each menu as m (m.path)}
          <li class="max-lg:min-w-0 max-lg:flex-1 {m.only === 'wide' ? 'max-lg:hidden' : m.only === 'phone' ? 'lg:hidden' : ''} {m.gap ? 'lg:mt-4' : ''}"><a href={m.path} aria-current={active(m.path) ? 'page' : undefined} class="flex min-h-13 flex-col items-center justify-center gap-0.5 rounded-full text-[0.6875rem] no-underline lg:min-h-11 lg:flex-row lg:justify-start lg:gap-3 lg:px-3.5 lg:text-[0.9375rem] {active(m.path) ? 'bg-tint font-semibold text-accent' : 'text-soft hover:text-ink lg:hover:bg-sunken'}"><Icon name={m.icon} />{m.name}</a></li>
        {/each}
      </ul>
      <button class="btn btn-quiet mt-auto hidden justify-start gap-3 px-3 font-normal text-soft lg:flex" onclick={signOut}><Icon name="out" />Keluar</button>
    </nav>
    <main id="isi" tabindex="-1" class="min-w-0 px-4 pt-6 pb-28 outline-none sm:px-8 lg:px-8 lg:pt-8 lg:pb-16">
      {#if route.path === '/'}
        <Beranda />
      {:else if match}
        {#await match.load() then page}
          {#key route.path}<page.default id={match.id} />{/key}
        {:catch}
          <p class="note">Halaman ini gagal dimuat, mungkin karena bot baru diperbarui. <button class="btn btn-quiet" onclick={() => location.reload()}>Muat ulang</button></p>
        {/await}
      {:else}
        <h1>Halaman tidak ada</h1>
        <p class="mt-2"><a class="text-accent underline" href="/">Kembali ke Beranda</a></p>
      {/if}
      {#if route.path === '/lainnya'}<div class="mt-8 flex flex-col gap-2 lg:hidden"><button class="btn" onclick={() => search?.open()}><Icon name="search" />Cari cepat</button><button class="btn" onclick={signOut}><Icon name="out" />Keluar dari panel</button></div>{/if}
    </main>
  </div>
  <Cari bind:this={search} />
{/if}
<Overlays />
