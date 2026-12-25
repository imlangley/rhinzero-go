<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { Answer, Group } from '../../lib/types.ts';
  import Load from '../../ui/Load.svelte';
  import Sheet from '../../ui/Sheet.svelte';

  const kinds: Record<string, string> = { image: 'Gambar', video: 'Video', audio: 'Audio', document: 'Dokumen', sticker: 'Stiker' };
  const page = resource<{ answers: Answer[]; media: Answer[] }>(() => '/answers');
  let adding = $state(false);
  const groups = resource<Group[]>(() => (adding ? '/groups' : null));
  let chat = $state('');
  let trigger = $state('');
  let text = $state('');

  async function drop(a: Answer, path: string, what: string) {
    if (await act({ title: `Hapus ${what}?`, detail: `Berlaku untuk ${a.chat}. Tidak bisa dikembalikan dari panel.`, label: 'Hapus', danger: true, done: 'Dihapus.', run: (o) => send('DELETE', `/${path}/${a.id}`, undefined, o) })) await page.reload();
  }
</script>

<div class="max-w-3xl">
  <Load from={page}>
    {#snippet children(d)}
      <section aria-labelledby="balasan">
        <div class="mb-2 flex flex-wrap items-center gap-3"><h2 id="balasan" class="grow">Balasan otomatis</h2><button class="btn" onclick={() => { chat = trigger = text = ''; adding = true; }}>Buat balasan</button></div>
        {#if d.answers.length}
          <ul class="rows">
            {#each d.answers as a (a.id)}
              <li class="row"><span class="min-w-0 grow"><span class="block font-medium wrap-break-word">{a.trigger}</span><span class="line-clamp-2 text-soft wrap-break-word">{a.kind === 'text' ? a.text : (kinds[a.kind] ?? a.kind)}</span><span class="block text-soft">{a.chat}, {when(a.at)}</span></span>
                <button class="btn btn-bad" onclick={() => drop(a, 'answers', `balasan “${a.trigger}”`)}>Hapus</button></li>
            {/each}
          </ul>
        {:else}<p class="text-soft">Belum ada. Di WhatsApp, balas sebuah pesan dengan .setrespon untuk memakai gambar atau stiker.</p>{/if}
      </section>
      <section class="mt-8" aria-labelledby="media">
        <h2 id="media" class="mb-2">Perintah dari media</h2>
        {#if d.media.length}
          <ul class="rows">
            {#each d.media as a (a.id)}
              <li class="row"><span class="min-w-0 grow"><span class="block font-medium wrap-break-word">.{a.text}</span><span class="block text-soft">{a.chat}, media {a.trigger}, {when(a.at)}</span></span>
                <button class="btn btn-bad" onclick={() => drop(a, 'media-commands', `perintah .${a.text} dari media`)}>Hapus</button></li>
            {/each}
          </ul>
        {:else}<p class="text-soft">Belum ada. Di WhatsApp, balas stiker atau media dengan .setcmd untuk membuatnya.</p>{/if}
      </section>
    {/snippet}
  </Load>
</div>

<Sheet title="Balasan otomatis baru" label="Simpan" done="Balasan disimpan." bind:open={adding} ready={!!chat && !!trigger.trim() && !!text.trim()} run={(o) => send('POST', '/answers', { chat, trigger, text }, o)} onsaved={page.reload}>
  <label class="flex flex-col gap-1.5">Grup<select class="field" bind:value={chat}><option value="" disabled>{groups.loading ? 'Memuat…' : 'Pilih grup'}</option>{#each groups.data ?? [] as g (g.id)}<option value={g.id}>{g.name || 'Tanpa nama'}</option>{/each}</select></label>
  {#if groups.error}<p class="text-bad" role="alert">{groups.error.message}</p>{/if}
  <label class="flex flex-col gap-1.5">Kalau ada yang menulis<input class="field" bind:value={trigger} maxlength="200" autocomplete="off" /></label>
  <label class="flex flex-col gap-1.5">Bot membalas<textarea class="field" bind:value={text} maxlength="4000"></textarea></label>
</Sheet>
