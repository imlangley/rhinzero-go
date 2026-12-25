<script lang="ts">
  import { act } from '../lib/actions.svelte.ts';
  import { send } from '../lib/api.ts';
  import { number, when } from '../lib/format.ts';
  import { resource } from '../lib/resource.svelte.ts';
  import type { GroupInfo, UserDetail } from '../lib/types.ts';
  import Avatar from '../ui/Avatar.svelte';
  import Icon from '../ui/Icon.svelte';
  import Load from '../ui/Load.svelte';

  // Who this chat is with, and the few switches worth having next to it.
  let { id, name, group, onclose }: { id: string; name: string; group: boolean; onclose: () => void } = $props();
  const path = $derived(`/${group ? 'groups' : 'users'}/${id}`);
  const info = resource<UserDetail | GroupInfo>(() => path);
  const main = ['ai', 'mute', 'onlyadmin', 'autosticker', 'autodownload'];

  async function toggle(key: string, label: string, box: HTMLInputElement) {
    const on = box.checked;
    if (!(await act({ label: 'Simpan', done: `${label} ${on ? 'nyala' : 'mati'}.`, run: (o) => send('PATCH', path, { key, value: on ? 'on' : 'off' }, o) }))) box.checked = !on;
    await info.reload();
  }
  async function block(on: boolean) {
    await act({ label: on ? 'Blokir' : 'Buka blokir', done: on ? 'User diblokir 24 jam.' : 'Blokir dibuka.', run: (o) => (on ? send('POST', `${path}/ban`, { hours: 24 }, o) : send('DELETE', `${path}/ban`, undefined, o)) });
    await info.reload();
  }
  const forget = () => act({ title: `Hapus riwayat chat ${name}?`, detail: 'Hanya salinan di panel yang terhapus, bukan pesan di WhatsApp. Tidak bisa dikembalikan.', label: 'Hapus riwayat', danger: true, done: 'Riwayat dihapus.', run: (o) => send('DELETE', `/inbox/${id}`, undefined, o) });
</script>

{#snippet user(u: UserDetail)}
  <dl class="rows bg-paper">
    <div class="row"><dt class="grow">Paket</dt><dd class="text-right text-soft">{u.owner ? 'Owner' : u.plan}{#if u.planEnds}<span class="block">sampai {when(u.planEnds)}</span>{/if}</dd></div>
    {#if !u.unlimited}<div class="row"><dt class="grow">Sisa jatah</dt><dd class="text-soft">{number(u.remaining)} dari {number(u.limit)}</dd></div>{/if}
    <div class="row"><dt class="grow">Kredit tetap</dt><dd class="text-soft">{number(u.credits)}</dd></div>
    <div class="row"><dt class="grow">Affinity</dt><dd class="text-soft">{u.affinity}</dd></div>
  </dl>
  {#if u.note}<p class="note bg-fill mt-3 whitespace-pre-wrap text-ink wrap-anywhere">{u.note}</p>{/if}
  {#if u.bannedUntil}<p class="mt-3 px-4 text-bad">Diblokir sampai {when(u.bannedUntil)}.</p>{/if}
  <div class="mt-4 flex flex-col gap-2"><a class="btn" href="/user/{id}">Buka profil lengkap</a>
    {#if u.bannedUntil}<button class="btn" onclick={() => block(false)}>Buka blokir</button>{:else if !u.owner}<button class="btn btn-bad" onclick={() => block(true)}>Blokir 24 jam</button>{/if}</div>
{/snippet}

{#snippet room(g: GroupInfo)}
  <p class="mb-4 text-center text-soft">{number(g.members)} anggota. Bot {g.botAdmin ? 'jadi admin' : 'bukan admin'}.</p>
  <ul class="rows bg-paper">{#each g.features.filter((f) => main.includes(f.key)) as f (f.key)}
    <li class="row"><label class="min-w-0 grow" for="i-{f.key}">{f.label}</label><input id="i-{f.key}" class="switch" type="checkbox" role="switch" checked={f.on} onchange={(e) => toggle(f.key, f.label, e.currentTarget)} /></li>{/each}</ul>
  <a class="btn mt-4 w-full" href="/grup/{id}">Buka setelan lengkap</a>
{/snippet}

<aside class="flex min-w-0 flex-col overflow-y-auto border-line p-4 max-xl:grow xl:w-80 xl:shrink-0 xl:border-l" aria-label="Info chat">
  <button class="btn btn-icon self-end" aria-label="Tutup info" onclick={onclose}><Icon name="close" size={18} /></button>
  <div class="mb-4 flex flex-col items-center gap-3"><Avatar {name} {group} size={84} /><h2 class="text-center text-xl wrap-anywhere">{name}</h2></div>
  <Load from={info} rows={4}>{#snippet children(d)}{#if group}{@render room(d as GroupInfo)}{:else}{@render user(d as UserDetail)}{/if}{/snippet}</Load>
  <button class="btn btn-quiet mt-2 text-bad" onclick={forget}>Hapus riwayat chat</button>
</aside>
