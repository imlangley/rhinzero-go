<script lang="ts">
  import { confirmPassword, dismiss, finished, keepKey, say, ui } from '../lib/actions.svelte.ts';
  import { ApiError, newKey } from '../lib/api.ts';
  import Icon from './Icon.svelte';

  let dialog = $state<HTMLDialogElement>();
  let word = $state('');
  let password = $state('');
  let needPassword = $state(false);
  let busy = $state(false);
  let error = $state('');
  let key = '';

  $effect(() => {
    if (!ui.ask) return;
    word = password = error = '';
    needPassword = busy = false;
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
      if (needPassword) {
        await confirmPassword(password);
        needPassword = false;
      }
      await ask.run({ key, confirm: ask.word });
      ok = true;
    } catch (err) {
      if (err instanceof ApiError && err.code === 'confirm_password') needPassword = true;
      else error = say(err);
      if (!keepKey(err)) key = newKey();
    }
    busy = false;
    if (ok) {
      close(true);
      finished(ask);
    }
  }
</script>

<dialog bind:this={dialog} class="w-[min(28rem,calc(100vw-2rem))] rounded-lg border border-line bg-raised p-0 text-ink shadow-[0_12px_32px_-8px_rgb(0_0_0/0.35)] backdrop:bg-black/45" aria-labelledby="ask-title" oncancel={(e) => { e.preventDefault(); close(false); }}>
  {#if ui.ask}
    <form class="flex flex-col gap-4 p-5" onsubmit={submit}>
      <h2 id="ask-title" class="text-lg">{ui.ask.title}</h2>
      {#if ui.ask.detail}<p class="text-soft wrap-break-word">{ui.ask.detail}</p>{/if}
      {#if ui.ask.word}
        <label class="flex flex-col gap-1.5"><span>Ketik <b>{ui.ask.word}</b> untuk melanjutkan</span>
          <input class="field" bind:value={word} autocomplete="off" autocapitalize="characters" spellcheck="false" /></label>
      {/if}
      {#if needPassword}
        <label class="flex flex-col gap-1.5"><span>Password panel</span>
          <input class="field" type="password" bind:value={password} autocomplete="current-password" /></label>
      {/if}
      {#if error}<p class="text-bad" role="alert">{error}</p>{/if}
      <div class="flex flex-wrap justify-end gap-2">
        <button type="button" class="btn" disabled={busy} onclick={() => close(false)}>Batal</button>
        <button class="btn {ui.ask.danger || ui.ask.word ? 'btn-bad' : 'btn-main'}" disabled={busy || (!!ui.ask.word && word !== ui.ask.word) || (needPassword && !password)}>{busy ? 'Sebentar…' : ui.ask.label}</button>
      </div>
    </form>
  {/if}
</dialog>

<div class="pointer-events-none fixed inset-x-3 bottom-[calc(4.75rem+env(safe-area-inset-bottom))] z-20 flex flex-col items-center gap-2 lg:bottom-5" role="status" aria-live="polite">
  {#each ui.toasts as t (t.id)}
    <div class="toast pointer-events-auto flex max-w-lg items-center gap-1 rounded-md bg-ink py-1 pr-1 pl-4 text-paper shadow-[0_8px_24px_-6px_rgb(0_0_0/0.4)]">
      {#if t.bad}<Icon name="alert" />{/if}
      <span class="px-1 py-2">{t.text}</span>
      {#if t.undo}<button class="min-h-11 rounded px-3 font-semibold underline" onclick={() => { t.undo?.(); dismiss(t.id); }}>Urungkan</button>{/if}
      <button class="flex min-h-11 min-w-11 items-center justify-center rounded" aria-label="Tutup" onclick={() => dismiss(t.id)}><Icon name="close" size={18} /></button>
    </div>
  {/each}
</div>

<style>
  .toast { animation: rise 220ms var(--ease-out); }
  @keyframes rise { from { opacity: 0; transform: translateY(0.75rem); } }
</style>
