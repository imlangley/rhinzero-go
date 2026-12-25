<script lang="ts">
  // A file picker that looks like the other buttons and works from the keyboard.
  let { label, accept, disabled = false, onfile }: { label: string; accept: string; disabled?: boolean; onfile: (form: FormData, name: string) => unknown } = $props();

  function pick(input: HTMLInputElement) {
    const file = input.files?.[0];
    input.value = '';
    if (!file) return;
    const form = new FormData();
    form.set('file', file);
    onfile(form, file.name);
  }
</script>

<label class="btn focus-within:outline-2 focus-within:outline-offset-2 focus-within:outline-accent">{label}<input class="sr-only" type="file" {accept} {disabled} onchange={(e) => pick(e.currentTarget)} /></label>
