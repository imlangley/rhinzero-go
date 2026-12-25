<script lang="ts">
  import { act } from '../../lib/actions.svelte.ts';
  import { send } from '../../lib/api.ts';
  import { number, took, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param } from '../../lib/router.svelte.ts';
  import type { AiInfo, Settings } from '../../lib/types.ts';
  import Icon from '../../ui/Icon.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Pick from '../../ui/Pick.svelte';
  import SettingRows from '../../ui/SettingRows.svelte';

  const days = $derived(param('hari') || '7');
  const info = resource<AiInfo>(() => `/ai?days=${days}`);
  const settings = resource<Settings>(() => '/settings');
  const usage = $derived.by(() => {
    const sum = new Map<string, { turns: number; tokens: number }>();
    for (const u of info.data?.usage ?? []) {
      const s = sum.get(u.name) ?? { turns: 0, tokens: 0 };
      // For models the metric total holds tokens, not time.
      sum.set(u.name, { turns: s.turns + u.count, tokens: s.tokens + u.totalMs });
    }
    return [...sum].sort((a, b) => b[1].tokens - a[1].tokens);
  });

  async function resetAll(kind: 'private' | 'group', name: string) {
    await act({ title: `Reset ingatan AI di semua ${name}?`, detail: 'Riwayat obrolan dan ringkasannya dihapus dan tidak bisa dikembalikan. Fakta yang diingat tentang user tetap ada.', label: 'Reset semua', danger: true, done: `Ingatan AI di semua ${name} direset.`, run: (o) => send('POST', '/ai/reset', { kind }, o) });
  }
</script>

<Page title="AI">
  <section aria-labelledby="batas">
    <h2 id="batas" class="mb-2">Batas</h2>
    <Load from={settings} rows={4}>{#snippet children()}<SettingRows from={settings} group="AI" />{/snippet}</Load>
    <p class="mt-3 text-soft">AI otomatis di chat pribadi, di grup, dan penjaganya ada di <a class="text-accent underline" href="/sistem/setelan">Setelan bot</a>.</p>
  </section>

  <section class="mt-8" aria-labelledby="ingatan">
    <h2 id="ingatan" class="mb-2">Ingatan obrolan</h2>
    <ul class="rows">
      <li><a class="row" href="/ai/ingatan"><span class="grow">Ukuran ingatan per chat</span><Icon name="next" /></a></li>
      <li class="row flex-wrap"><span class="grow basis-40">Reset semua sekaligus</span><button class="btn btn-bad" onclick={() => resetAll('private', 'chat pribadi')}>Chat pribadi</button><button class="btn btn-bad" onclick={() => resetAll('group', 'grup')}>Grup</button></li>
    </ul>
  </section>

  <section class="mt-8" aria-labelledby="pakai">
    <div class="mb-2 flex items-center justify-between gap-3"><h2 id="pakai">Pemakaian per model</h2><Pick label="Rentang" name="hari" options={[['', '7 hari'], ['1', 'Hari ini'], ['30', '30 hari'], ['90', '90 hari']]} /></div>
    <Load from={info}>
      {#snippet children(i)}
        {#if usage.length}
          <div class="card"><table class="num w-full text-right"><thead class="text-soft"><tr class="border-b border-line"><th class="py-2 text-left font-normal" scope="col">Model</th><th class="py-2 font-normal" scope="col">Panggilan</th><th class="py-2 font-normal" scope="col">Token</th></tr></thead>
            <tbody>{#each usage as [model, u] (model)}<tr class="border-b border-line"><th scope="row" class="py-2.5 pr-3 text-left font-medium wrap-anywhere">{model}</th><td>{number(u.turns)}</td><td>{number(u.tokens)}</td></tr>{/each}</tbody></table></div>
        {:else}<p class="note">Belum ada panggilan AI yang tercatat di rentang ini.</p>{/if}

        <h2 class="mt-8 mb-2">Model yang dipakai</h2>
        {#if i.models.length}<dl class="rows">{#each i.models as m (m.role)}<div class="row flex-wrap gap-y-0"><dt class="grow">{m.role}</dt><dd class="text-soft wrap-anywhere">{m.model}</dd></div>{/each}</dl>{:else}<p class="note">Model AI belum diatur di .env.</p>{/if}
        <p class="mt-2 text-soft">Diatur di .env server.{#if !i.configured} Alamat layanan AI belum diisi.{/if}</p>
        {#if i.guards.length}<h2 class="mt-8 mb-2">Topik yang dijaga</h2><ul class="flex flex-wrap gap-2">{#each i.guards as g (g)}<li class="tag">{g}</li>{/each}</ul>{/if}

        <h2 class="mt-8 mb-2">Alat yang terakhir dipakai</h2>
        {#if i.tools.length}<ul class="rows num">{#each i.tools as t, n (n)}<li class="row"><span class="min-w-0 grow truncate font-medium">{t.name}</span><span class="tag {t.status === 'success' ? 'tag-good' : 'tag-warn'}">{t.status === 'success' ? 'berhasil' : t.status}</span><span class="text-soft">{took(t.ms)}</span><span class="text-soft max-sm:hidden">{when(Date.parse(t.at))}</span></li>{/each}</ul>
        {:else}<p class="note">AI belum memakai alat sejak bot menyala.</p>{/if}
      {/snippet}
    </Load>
  </section>
</Page>
