<script lang="ts">
  import { say, toast } from '../../lib/actions.svelte.ts';
  import { get, query } from '../../lib/api.ts';
  import { resource } from '../../lib/resource.svelte.ts';
  import { param, setParam } from '../../lib/router.svelte.ts';
  import type { AuditEntry } from '../../lib/types.ts';
  import AuditList from '../../ui/AuditList.svelte';
  import Load from '../../ui/Load.svelte';
  import Page from '../../ui/Page.svelte';

  const size = 50;
  const path = (before?: number) => '/audit' + query({ origin: param('dari'), action: param('jenis'), limit: size, before });
  const audit = resource<AuditEntry[]>(() => path());
  let done = $state(false);
  let busy = $state(false);

  async function more() {
    busy = true;
    try {
      const next = await get<AuditEntry[]>(path(audit.data?.at(-1)?.id));
      audit.set([...(audit.data ?? []), ...next]);
      done = next.length < size;
    } catch (err) {
      toast(say(err), { bad: true });
    }
    busy = false;
  }
  const pick = (name: string) => (e: Event & { currentTarget: HTMLSelectElement }) => {
    done = false;
    setParam(name, e.currentTarget.value);
  };
</script>

<Page title="Catatan perubahan" back="/sistem" lead="Disimpan 1 tahun dan tidak bisa dihapus dari panel.">
  <div class="mb-4 grid gap-2 sm:grid-cols-2">
    <label><span class="sr-only">Asal</span><select class="field" value={param('dari')} onchange={pick('dari')}>
      <option value="">Dari mana saja</option><option value="panel">Panel</option><option value="whatsapp">WhatsApp</option><option value="system">Bot</option></select></label>
    <label><span class="sr-only">Jenis</span><select class="field" value={param('jenis')} onchange={pick('jenis')}>
      <option value="">Semua jenis</option><option value="user.">User dan kredit</option><option value="group.">Grup</option><option value="settings">Setelan</option><option value="sticker.">Stiker</option><option value="broadcast.">Siaran</option><option value="whatsapp.">Sambungan WhatsApp</option><option value="alert">Peringatan ke owner</option><option value="view.">Isi pribadi dibuka</option><option value="panel.">Masuk panel</option><option value="command">Perintah owner</option></select></label>
  </div>
  <Load from={audit}>
    {#snippet children(list)}
      {#if list.length}
        <AuditList {list} />
        {#if list.length >= size && !done}<button class="btn mt-4 w-full" disabled={busy} onclick={more}>{busy ? 'Memuat…' : 'Muat yang lebih lama'}</button>{/if}
      {:else}<p class="note">Belum ada catatan yang cocok.</p>{/if}
    {/snippet}
  </Load>
</Page>
