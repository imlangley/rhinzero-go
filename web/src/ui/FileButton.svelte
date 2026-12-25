<script lang="ts">
  import Icon, { type IconName } from './Icon.svelte';

  // A file picker that looks like the other buttons and works from the keyboard.
  let { label, accept, icon, disabled = false, onfile }: { label: string; accept: string; icon?: IconName; disabled?: boolean; onfile: (form: FormData, name: string) => unknown } = $props();

  function pick(input: HTMLInputElement) {
    const file = input.files?.[0];
    input.value = '';
    if (!file) return;
    const form = new FormData();
    form.set('file', file);
    onfile(form, file.name);
  }
</script>

<label title={icon ? label : undefined} class="btn {icon ? 'btn-icon shrink-0 self-end' : ''} focus-within:outline-2 focus-within:outline-offset-2 focus-within:outline-accent">{#if icon}<Icon name={icon} /><span class="sr-only">{label}</span>{:else}{label}{/if}<input class="sr-only" type="file" {accept} {disabled} onchange={(e) => pick(e.currentTarget)} /></label>
