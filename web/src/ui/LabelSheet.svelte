<script lang="ts">
  import { send } from '../lib/api.ts';
  import { span } from '../lib/format.ts';
  import Sheet from './Sheet.svelte';

  // Own text, automatic text or nothing, for the About and for group tags.
  let { title, path, max, mode, text, inheritable = false, open = $bindable(), onsaved }: { title: string; path: string; max: number; mode: string; text: string; inheritable?: boolean; open: boolean; onsaved: () => unknown } = $props();
  let pick = $state('on');
  let words = $state('');
  let hours = $state(0);
  $effect(() => {
    if (open) [pick, words, hours] = [mode, text, 0];
  });
  const length = $derived([...words.trim()].length);
  const choices = $derived([...(inheritable ? [['', 'Ikut setelan semua grup']] : []), ['on', 'Otomatis'], ['text', 'Tulisan sendiri'], ['off', 'Tidak tampil']]);
</script>

<Sheet {title} label="Simpan" done="Label disimpan." bind:open ready={pick !== 'text' || (length > 0 && length <= max)} run={(o) => send('PATCH', path, { mode: pick, text: words, hours }, o)} {onsaved}>
  <fieldset><legend class="sr-only">Isi</legend>{#each choices as [value, name] (value)}<label class="flex min-h-11 items-center gap-2.5"><input type="radio" class="size-5" bind:group={pick} {value} />{name}</label>{/each}</fieldset>
  {#if pick === 'text'}
    <label class="flex flex-col gap-1.5">Tulisan<input class="field" bind:value={words} /><span class="num {length > max ? 'text-bad' : 'text-soft'}">{length} dari {max} huruf</span></label>
    <label class="flex flex-col gap-1.5">Lama<select class="field" bind:value={hours}><option value={0}>Sampai diganti</option>{#each [6, 24, 72, 168, 720] as h (h)}<option value={h}>{span(h * 3_600_000)}</option>{/each}</select></label>
  {/if}
</Sheet>
