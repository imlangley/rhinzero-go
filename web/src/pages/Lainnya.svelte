<script lang="ts">
  import Icon, { type IconName } from '../ui/Icon.svelte';
  import Page from '../ui/Page.svelte';

  const items: { path: string; name: string; about: string; icon: IconName }[] = [
    { path: '/konten', name: 'Konten', about: 'Stiker, balasan, kata terlarang, audio, menu', icon: 'content' },
    { path: '/siaran', name: 'Siaran', about: 'Satu pesan ke banyak grup, sekarang atau nanti', icon: 'cast' },
    { path: '/jadwal', name: 'Jadwal', about: 'Semua yang akan dikirim bot sendiri', icon: 'wait' },
    { path: '/laporan', name: 'Laporan', about: 'Perintah, user, grup, dan kredit', icon: 'chart' },
    { path: '/ai', name: 'AI', about: 'Mode, batas, ingatan, dan rekaman', icon: 'ai' },
    { path: '/sistem', name: 'Sistem', about: 'WhatsApp, setelan, unduhan, penyimpanan, log', icon: 'system' },
  ];
</script>

<Page title="Lainnya">
  <ul class="rows">
    {#each items as m (m.path)}
      <li><a class="row" href={m.path}><span class="flex size-10 shrink-0 items-center justify-center rounded-[0.75rem] bg-tint text-accent"><Icon name={m.icon} /></span><span class="min-w-0 grow"><span class="block font-medium">{m.name}</span><span class="block text-soft">{m.about}</span></span><span class="text-soft"><Icon name="next" size={18} /></span></a></li>
    {/each}
  </ul>
</Page>
