<script lang="ts">
  import { act } from '../lib/actions.svelte.ts';
  import { send } from '../lib/api.ts';
  import { number } from '../lib/format.ts';
  import type { Resource } from '../lib/resource.svelte.ts';
  import type { Setting, Settings } from '../lib/types.ts';

  // The rows of one settings group, saved one at a time.
  let { from, group }: { from: Resource<Settings>; group: string } = $props();
  const list = $derived(from.data?.settings.filter((s) => s.group === group) ?? []);
  let drafts = $state<Record<string, string>>({});
  const draft = (s: Setting) => drafts[s.key] ?? (s.kind === 'number' && s.value === '0' ? '' : s.value);
  const changed = (s: Setting) => drafts[s.key] !== undefined && drafts[s.key] !== (s.kind === 'number' && s.value === '0' ? '' : s.value);

  const write = (key: string, value: string) => (o: { key?: string }) => send('PATCH', '/settings', { version: from.data?.version, key, value }, o);

  async function save(s: Setting, value: string) {
    const before = s.value;
    const ok = await act({
      label: 'Simpan', done: `${s.label} disimpan.${s.restart ? ' Berlaku setelah bot restart.' : ''}`, run: write(s.key, value),
      undo: async (o) => { await write(s.key, before)(o); await from.reload(); },
    });
    if (ok) delete drafts[s.key];
    await from.reload();
    return ok;
  }
  async function toggle(s: Setting, box: HTMLInputElement) {
    if (!(await save(s, box.checked ? 'on' : 'off'))) box.checked = s.value === 'on';
  }
  async function choose(s: Setting, select: HTMLSelectElement) {
    if (!(await save(s, select.value))) select.value = s.value;
  }
</script>

<ul class="rows">
  {#each list as s (s.key)}
    <li class="row flex-wrap gap-y-2" id="setelan-{s.key}">
      <label class="min-w-0 grow basis-52" for="s-{s.key}"><span class="block">{s.label}</span>{#if s.hint || s.default}<span class="block text-soft">{s.hint}{#if s.kind === 'number' && s.min && s.max && s.default}. {number(s.min)} sampai {number(s.max)}, kosong berarti {s.default.toLowerCase()}{/if}</span>{/if}</label>
      {#if s.kind === 'toggle'}
        <input id="s-{s.key}" class="switch" type="checkbox" role="switch" checked={s.value === 'on'} onchange={(e) => toggle(s, e.currentTarget)} />
      {:else if s.kind === 'choice'}
        <select id="s-{s.key}" class="field w-auto min-w-40 max-sm:w-full" value={s.value} onchange={(e) => choose(s, e.currentTarget)}>{#each s.choices ?? [] as c (c.value)}<option value={c.value}>{c.label}</option>{/each}</select>
      {:else}
        <form class="flex w-full gap-2 sm:w-72" onsubmit={(e) => { e.preventDefault(); if (changed(s)) void save(s, drafts[s.key]!.trim() || (s.kind === 'number' ? '0' : '')); }}>
          <input id="s-{s.key}" class="field num" inputmode={s.kind === 'number' ? 'numeric' : undefined} maxlength={s.kind === 'text' ? s.max || 200 : 9} placeholder={s.default ?? ''} value={draft(s)} oninput={(e) => (drafts[s.key] = e.currentTarget.value)} autocomplete="off" />
          {#if changed(s)}<button class="btn btn-main">Simpan</button>{/if}
        </form>
      {/if}
    </li>
  {/each}
</ul>
