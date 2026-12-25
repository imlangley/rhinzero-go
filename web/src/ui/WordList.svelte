<script lang="ts">
  import type { CallOptions } from '../lib/api.ts';
  import { act } from '../lib/actions.svelte.ts';
  import Icon from './Icon.svelte';

  // A small editable list of words. Removing one can be undone.
  let { title, hint, items, placeholder, change, onsaved }: { title: string; hint: string; items: string[]; placeholder: string; change: (value: string, add: boolean) => (o: CallOptions) => Promise<unknown>; onsaved: () => unknown } = $props();
  let value = $state('');
  const id = $props.id();

  async function add(e: SubmitEvent) {
    e.preventDefault();
    const word = value.trim();
    if (!word) return;
    if (await act({ label: 'Tambah', done: `${word} ditambah.`, run: change(word, true) })) value = '';
    await onsaved();
  }
  async function drop(word: string) {
    await act({ label: 'Hapus', done: `${word} dihapus.`, run: change(word, false), undo: async (o) => { await change(word, true)(o); await onsaved(); } });
    await onsaved();
  }
</script>

<section class="mt-8" aria-labelledby={id}>
  <h2 {id}>{title}</h2>
  <p class="mb-3 text-soft">{hint}</p>
  {#if items.length}
    <ul class="mb-3 flex flex-wrap gap-2">
      {#each items as word (word)}<li class="inline-flex max-w-full items-center rounded-full bg-fill pl-4"><span class="min-w-0 truncate">{word}</span><button class="flex min-h-11 min-w-11 items-center justify-center text-soft hover:text-bad" aria-label="Hapus {word}" onclick={() => drop(word)}><Icon name="close" size={16} /></button></li>{/each}
    </ul>
  {/if}
  <form class="flex gap-2" onsubmit={add}><input class="field" aria-label="Tambah ke {title}" {placeholder} bind:value autocomplete="off" autocapitalize="none" spellcheck="false" /><button class="btn" disabled={!value.trim()}>Tambah</button></form>
</section>
