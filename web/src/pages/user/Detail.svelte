<script lang="ts">
  import { act, say, toast } from '../../lib/actions.svelte.ts';
  import { get, query, send, type CallOptions } from '../../lib/api.ts';
  import { number, span, when } from '../../lib/format.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import type { AuditEntry, UserDetail } from '../../lib/types.ts';
  import AuditList from '../../ui/AuditList.svelte';
  import Icon from '../../ui/Icon.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';
  import Sheet from '../../ui/Sheet.svelte';
  import Kredit from './Transaksi.svelte';

  let { id }: { id: string } = $props();
  const user = resource<UserDetail>(() => `/users/${id}`);
  const changes = resource<AuditEntry[]>(() => '/audit' + query({ target: id, limit: 10 }));
  let shownNumber = $state('');
  let creditOpen = $state(false);
  let creditMode = $state<'tambah' | 'kurangi'>('tambah');
  let amount = $state<number>();
  let reason = $state('');
  let banOpen = $state(false);
  let banHours = $state(24);

  const tiers: [string, string][] = [['', 'Otomatis dari XP'], ['stranger', 'Stranger'], ['acquaintance', 'Acquaintance'], ['homie', 'Homie'], ['confidant', 'Confidant'], ['inseparable', 'Inseparable']];
  const plans: [string, string][] = [['free', 'Free'], ['lite', 'Lite'], ['plus', 'Plus'], ['pro', 'Pro'], ['vip', 'VIP']];
  const name = (u: UserDetail) => u.name || u.number;
  const refresh = () => Promise.all([user.reload(), changes.reload()]);
  const patch = (body: object) => (o: CallOptions) => send('PATCH', `/users/${id}`, body, o);

  async function reveal() {
    try {
      shownNumber = await get<string>(`/users/${id}/number`);
      void changes.reload();
    } catch (err) {
      toast(say(err), { bad: true });
    }
  }
  async function setPlan(u: UserDetail, select: HTMLSelectElement) {
    const [plan, label] = plans[select.selectedIndex]!;
    const ok = await act({ title: `Ganti paket ${name(u)} jadi ${label}?`, detail: `Sekarang ${u.plan}. Jatah kredit per 12 jam langsung mengikuti paket baru.`, label: `Jadikan ${label}`, done: `Paket diganti jadi ${label}.`, run: patch({ plan }) });
    if (!ok) select.value = u.plan.toLowerCase();
    await refresh();
  }
  async function setTier(u: UserDetail, affinity: string) {
    const before = u.affinityOverride;
    await act({ label: 'Simpan', done: 'Affinity disimpan.', run: patch({ affinity }), undo: async (o) => { await patch({ affinity: before })(o); await refresh(); } });
    await refresh();
  }
  async function resetWindow(u: UserDetail) {
    await act({ title: `Reset jatah ${name(u)}?`, detail: 'Jatah 12 jam ini penuh lagi dan batas laju perintahnya dihapus. Kredit tetap tidak berubah.', label: 'Reset jatah', done: 'Jatah direset.',
      run: async (o) => { await send('POST', `/users/${id}/reset-window`, undefined, o); await send('POST', `/users/${id}/reset-rate`, undefined, o); } });
    await refresh();
  }
  async function unban(u: UserDetail) {
    await act({ title: `Buka blokir ${name(u)}?`, detail: 'Orang ini langsung bisa memakai bot lagi.', label: 'Buka blokir', done: 'Blokir dibuka.', run: (o) => send('DELETE', `/users/${id}/ban`, undefined, o) });
    await refresh();
  }
  async function forget(u: UserDetail) {
    await act({ title: `Hapus ${number(u.personal.facts)} ingatan AI tentang ${name(u)}?`, detail: 'Berlaku di semua chat dan tidak bisa dikembalikan.', label: 'Hapus ingatan', word: 'HAPUS', done: 'Ingatan dihapus.', run: (o) => send('DELETE', `/users/${id}/facts`, undefined, o) });
    await refresh();
  }
</script>

<Load from={user} rows={8}>
  {#snippet children(u)}
    <Page title={u.name || 'Tanpa nama'} back="/user">
      <div class="-mt-3 mb-8 flex flex-wrap items-center gap-x-3 gap-y-2">
        <span class="num">{shownNumber || u.number}</span>
        {#if !shownNumber}<button class="btn btn-quiet" onclick={reveal}>Lihat nomor</button>{/if}
        {#if u.owner}<span class="tag">owner</span>{/if}
        {#if u.bannedUntil}<span class="tag tag-bad">diblokir sampai {when(u.bannedUntil)}</span>{/if}
      </div>

      <section aria-labelledby="kredit">
        <h2 id="kredit" class="mb-2">Kredit dan paket</h2>
        <dl class="rows num">
          <div class="row"><dt class="grow">Paket</dt><dd>
            {#if u.owner}Owner, tanpa batas{:else}<select class="field" aria-label="Paket" value={u.plan.toLowerCase()} onchange={(e) => setPlan(u, e.currentTarget)}>{#each plans as [key, label] (key)}<option value={key}>{label}</option>{/each}</select>{/if}</dd></div>
          {#if !u.unlimited}<div class="row flex-wrap"><dt class="grow">Jatah 12 jam<span class="block text-soft">penuh lagi {when(u.windowReset)}</span></dt><dd class="flex items-center gap-3">{number(u.remaining)} dari {number(u.limit)}<button class="btn" onclick={() => resetWindow(u)}>Reset</button></dd></div>{/if}
          <div class="row flex-wrap"><dt class="grow">Kredit tetap</dt><dd class="flex items-center gap-3">{number(u.credits)}<button class="btn" onclick={() => { amount = undefined; reason = ''; creditMode = 'tambah'; creditOpen = true; }}>Ubah</button></dd></div>
          <div class="row"><dt class="grow">Affinity<span class="block text-soft">{number(u.xp)} XP</span></dt><dd>
            {#if u.owner}Soulbound{:else}<select class="field" aria-label="Affinity" value={u.affinityOverride} onchange={(e) => setTier(u, e.currentTarget.value)}>{#each tiers as [key, label] (key)}<option value={key}>{key || !u.affinityOverride ? label : 'Otomatis dari XP'}{!key && !u.affinityOverride ? ` (${u.affinity})` : ''}</option>{/each}</select>{/if}</dd></div>
        </dl>
      </section>

      <section class="mt-8" aria-labelledby="pakai">
        <h2 id="pakai" class="mb-2">Pemakaian 30 hari</h2>
        {#if u.spending.length}
          <table class="num w-full text-right">
            <thead class="text-soft"><tr class="border-b border-line"><th class="py-2 text-left font-normal" scope="col">Perintah</th><th class="py-2 font-normal" scope="col">Kali</th><th class="py-2 font-normal" scope="col">Kredit</th></tr></thead>
            <tbody>{#each u.spending as s (s.command)}<tr class="border-b border-line"><th scope="row" class="py-2.5 text-left font-medium">{s.command}</th><td>{number(s.runs)}</td><td>{number(s.credits)}</td></tr>{/each}</tbody>
          </table>
        {:else}<p class="note">Belum memakai kredit dalam 30 hari.</p>{/if}
        <p class="num mt-2 text-soft">Terakhir aktif {when(u.lastSeen) || 'belum pernah'}. Dikenal bot sejak {when(u.created)}.</p>
      </section>

      <section class="mt-8" aria-labelledby="pribadi">
        <h2 id="pribadi">Isi pribadi</h2>
        <p class="mb-2 text-soft">Setiap kali dibuka, dicatat di Catatan perubahan.</p>
        <ul class="rows num">
          <li><a class="row" href="/user/{id}/ingatan"><span class="grow">Ingatan AI</span><span class="text-soft">{number(u.personal.facts)}</span><Icon name="next" /></a></li>
          <li><a class="row" href="/user/{id}/pengingat"><span class="grow">Pengingat</span>{#if u.personal.failed}<span class="tag tag-warn">{u.personal.failed} gagal</span>{/if}<span class="text-soft">{number(u.personal.pending)} aktif</span><Icon name="next" /></a></li>
          <li><a class="row" href="/ai/chat/{id}"><span class="grow">Obrolan dengan AI</span><Icon name="next" /></a></li>
          <li><a class="row" href="/ai/rekaman/{id}"><span class="grow">Rekaman 24 jam terakhir</span><Icon name="next" /></a></li>
        </ul>
      </section>

      <section class="mt-8" aria-labelledby="riwayat"><h2 id="riwayat" class="mb-2">Riwayat kredit</h2><Kredit user={id} /></section>

      <section class="mt-8" aria-labelledby="catatan"><h2 id="catatan" class="mb-2">Perubahan terakhir</h2>
        <Load from={changes} rows={2}>{#snippet children(list)}{#if list.length}<AuditList {list} />{:else}<p class="note">Belum pernah diubah.</p>{/if}{/snippet}</Load></section>

      {#if !u.owner}
        <section class="mt-10 flex flex-wrap gap-2" aria-label="Tindakan lain">
          {#if u.bannedUntil}<button class="btn" onclick={() => unban(u)}>Buka blokir</button>{:else}<button class="btn btn-bad" onclick={() => { banHours = 24; banOpen = true; }}>Blokir</button>{/if}
          <button class="btn btn-bad" disabled={!u.personal.facts} onclick={() => forget(u)}>Hapus ingatan AI</button>
        </section>
      {/if}
    </Page>

    <Sheet title="Ubah kredit tetap {name(u)}" label={creditMode === 'tambah' ? 'Tambah kredit' : 'Kurangi kredit'} danger={creditMode === 'kurangi'} done="Kredit tetap diubah." bind:open={creditOpen}
      ready={!!amount && amount > 0 && Number.isInteger(amount) && !!reason.trim() && (creditMode === 'tambah' || amount <= u.credits)}
      run={(o) => send('POST', `/users/${id}/credits`, { amount: creditMode === 'tambah' ? amount : -(amount ?? 0), reason }, o)} onsaved={refresh}>
      <fieldset class="flex gap-5"><legend class="sr-only">Arah</legend>
        {#each ['tambah', 'kurangi'] as const as mode (mode)}<label class="flex min-h-11 items-center gap-2 capitalize"><input type="radio" bind:group={creditMode} value={mode} class="size-5" />{mode}</label>{/each}</fieldset>
      <label class="flex flex-col gap-1.5">Jumlah<input class="field num" type="number" inputmode="numeric" min="1" max={creditMode === 'kurangi' ? u.credits : 1000000000} step="1" bind:value={amount} required /></label>
      <label class="flex flex-col gap-1.5">Alasan<input class="field" bind:value={reason} maxlength="200" required /></label>
      <p class="num text-soft">Sekarang {number(u.credits)}{#if amount}, nanti {number(Math.max(0, u.credits + (creditMode === 'tambah' ? amount : -amount)))}{/if}. {creditMode === 'kurangi' && amount && amount > u.credits ? 'Kreditnya tidak sebanyak itu.' : ''}</p>
    </Sheet>

    <Sheet title="Blokir {name(u)}?" label="Blokir" danger done="User diblokir." bind:open={banOpen} run={(o) => send('POST', `/users/${id}/ban`, { hours: banHours }, o)} onsaved={refresh}>
      <p class="text-soft">Selama diblokir, bot tidak menanggapi orang ini di chat mana pun.</p>
      <label class="flex flex-col gap-1.5">Lama
        <select class="field" bind:value={banHours}>{#each [1, 24, 72, 168, 720, 8760] as h (h)}<option value={h}>{span(h * 3_600_000)}</option>{/each}</select></label>
    </Sheet>
  {/snippet}
</Load>
