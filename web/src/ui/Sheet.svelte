<script lang="ts">
  import type { Snippet } from 'svelte';
  import { finished, keepKey, say } from '../lib/actions.svelte.ts';
  import { newKey, type CallOptions } from '../lib/api.ts';

  // A small form in a dialog. run gets a key that survives a lost connection.
  let { title, label, done, open = $bindable(), ready = true, danger = false, run, onsaved, children }: {
    title: string; label: string; done: string; open: boolean; ready?: boolean; danger?: boolean;
    run: (opts: CallOptions) => Promise<unknown>; onsaved?: () => unknown; children: Snippet;
  } = $props();
  let dialog = $state<HTMLDialogElement>();
  let busy = $state(false);
  let error = $state('');
  let key = '';

  $effect(() => {
    if (open) {
      key = newKey();
      error = '';
      dialog?.showModal();
    } else dialog?.close();
  });

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    if (busy || !ready) return;
    busy = true;
    error = '';
    try {
      await run({ key });
      open = false;
      finished({ label, done, run });
      onsaved?.();
    } catch (err) {
      error = say(err);
      if (!keepKey(err)) key = newKey();
    }
    busy = false;
  }
</script>

<dialog bind:this={dialog} class="w-[min(30rem,calc(100vw-2rem))] rounded-lg border border-line bg-raised p-0 text-ink shadow-[0_12px_32px_-8px_rgb(0_0_0/0.35)] backdrop:bg-black/45" aria-label={title} onclose={() => (open = false)}>
  {#if open}
    <form class="flex flex-col gap-4 p-5" onsubmit={submit}>
      <h2 class="text-lg">{title}</h2>
      {@render children()}
      {#if error}<p class="text-bad" role="alert">{error}</p>{/if}
      <div class="flex flex-wrap justify-end gap-2">
        <button type="button" class="btn" disabled={busy} onclick={() => (open = false)}>Batal</button>
        <button class="btn {danger ? 'btn-bad' : 'btn-main'}" disabled={busy || !ready}>{busy ? 'Sebentar…' : label}</button>
      </div>
    </form>
  {/if}
</dialog>
