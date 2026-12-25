<script lang="ts">
  import { initials } from '../lib/format.ts';
  import Icon from './Icon.svelte';

  // Letters on a colour that stays the same for a name. People are round, groups are square.
  let { name, group = false, size = 44 }: { name: string; group?: boolean; size?: number } = $props();
  const hues = [25, 65, 110, 175, 235, 295, 345];
  const hue = $derived(hues[[...name].reduce((n, c) => (n * 31 + c.codePointAt(0)!) % 9973, 7) % hues.length]);
  const letters = $derived(initials(name));
</script>

<span class="face flex shrink-0 items-center justify-center font-semibold {group ? 'rounded-[30%]' : 'rounded-full'}" style:--hue={hue} style:width="{size}px" style:height="{size}px" style:font-size="{Math.round(size * 0.36)}px" aria-hidden="true">{#if letters}{letters}{:else}<Icon name={group ? 'group' : 'user'} size={Math.round(size * 0.52)} />{/if}</span>

<style>
  .face { background: light-dark(oklch(89% 0.055 var(--hue)), oklch(37% 0.065 var(--hue))); color: light-dark(oklch(40% 0.09 var(--hue)), oklch(90% 0.05 var(--hue))); }
</style>
