<script lang="ts">
  import { param, setParam } from '../lib/router.svelte.ts';
  import Icon from './Icon.svelte';

  // With onsearch the text stays out of the address, for words that may be a number.
  let { label, name = 'q', value, onsearch }: { label: string; name?: string; value?: string; onsearch?: (text: string) => void } = $props();
  let timer = 0;
  // Waits for a pause in typing, so one word is one request.
  const typed = (e: Event & { currentTarget: HTMLInputElement }) => {
    const text = e.currentTarget.value.trim();
    clearTimeout(timer);
    timer = setTimeout(() => (onsearch ? onsearch(text) : setParam(name, text)), 250);
  };
</script>

<label class="relative block min-w-0 grow">
  <span class="sr-only">{label}</span>
  <span class="pointer-events-none absolute inset-y-0 left-3.5 flex items-center text-soft"><Icon name="search" /></span>
  <input class="field rounded-full pl-10.5" type="search" placeholder={label} value={value ?? param(name)} oninput={typed} autocomplete="off" spellcheck="false" />
</label>
