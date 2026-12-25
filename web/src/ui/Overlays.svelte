<script lang="ts">
  import { dismiss, finished, keepKey, say, ui } from '../lib/actions.svelte.ts';
  import { newKey } from '../lib/api.ts';
  import Icon from './Icon.svelte';

  let dialog = $state<HTMLDialogElement>();
  let busy = $state(false);
  let error = $state('');
  let key = '';

  $effect(() => {
    if (!ui.ask) return;
    error = '';
    busy = false;
    key = newKey();
    dialog?.showModal();
  });

  function close(ok: boolean) {
    const ask = ui.ask;
    if (busy || !ask) return;
    ui.ask = null;
    dialog?.close();
    ask.finish(ok);
  }

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    const ask = ui.ask;
    if (!ask || busy) return;
    busy = true;
    error = '';
    let ok = false;
    try {
      await ask.run({ key });
      ok = true;
    } catch (err) {
      error = say(err);
      if (!keepKey(err)) key = newKey();
    }
    busy = false;
    if (ok) {
      close(true);
      finished(ask);
    }
  }
</script>

<dialog bind:this={dialog} class="w-[min(28rem,calc(100vw-2rem))] sheet" aria-labelledby="ask-title" oncancel={(e) => { e.preventDefault(); close(false); }}>
  {#if ui.ask}
    <form class="flex flex-col gap-4 p-5" onsubmit={submit}>
      <h2 id="ask-title" class="text-lg">{ui.ask.title}</h2>
      {#if ui.ask.detail}<p class="text-soft wrap-break-word">{ui.ask.detail}</p>{/if}
      {#if error}<p class="text-bad" role="alert">{error}</p>{/if}
      <div class="flex flex-wrap justify-end gap-2 max-sm:*:flex-1">
        <button type="button" class="btn" disabled={busy} onclick={() => close(false)}>Batal</button>
        <button class="btn {ui.ask.danger ? 'btn-bad' : 'btn-main'}" disabled={busy}>{busy ? 'Sebentar…' : ui.ask.label}</button>
      </div>
    </form>
  {/if}
</dialog>

<div class="pointer-events-none fixed inset-x-3 bottom-[calc(4.75rem+env(safe-area-inset-bottom))] z-20 flex flex-col items-center gap-2 lg:bottom-5" role="status" aria-live="polite">
  {#each ui.toasts as t (t.id)}
    <div class="pointer-events-auto animate-[rise_260ms_var(--ease-out)] flex max-w-lg items-center gap-1 rounded-lg bg-ink py-1 pr-1 pl-4 text-paper shadow-[0_8px_24px_-6px_rgb(0_0_0/0.4)]">
      {#if t.bad}<Icon name="alert" />{/if}
      <span class="px-1 py-2">{t.text}</span>
      {#if t.undo}<button class="min-h-11 rounded-full px-3 font-semibold underline" onclick={() => { t.undo?.(); dismiss(t.id); }}>Urungkan</button>{/if}
      <button class="flex min-h-11 min-w-11 items-center justify-center rounded-full" aria-label="Tutup" onclick={() => dismiss(t.id)}><Icon name="close" size={18} /></button>
    </div>
  {/each}
</div>
