<script lang="ts">
  import { say } from '../lib/actions.svelte.ts';
  import { send } from '../lib/api.ts';
  import { session } from '../lib/session.svelte.ts';

  let password = $state('');
  let error = $state('');
  let busy = $state(false);

  async function submit(e: SubmitEvent) {
    e.preventDefault();
    busy = true;
    error = '';
    try {
      await send('POST', '/session', { password });
      session.state = 'in';
    } catch (err) {
      error = say(err);
      password = '';
    }
    busy = false;
  }
</script>

<svelte:head><title>Masuk · Rhinzero</title></svelte:head>

<main class="mx-auto flex min-h-dvh w-full max-w-sm flex-col justify-center gap-6 px-5 pb-[18vh]">
  <div>
    <h1 class="text-2xl">Rhinzero</h1>
    <p class="mt-1 text-soft">Masuk untuk memantau dan mengatur bot.</p>
  </div>
  <form class="flex flex-col gap-4" onsubmit={submit}>
    <label class="flex flex-col gap-1.5"><span class="font-medium">Password panel</span>
      <!-- svelte-ignore a11y_autofocus -->
      <input class="field" type="password" bind:value={password} autocomplete="current-password" required autofocus aria-invalid={!!error} aria-describedby="login-error" /></label>
    <p id="login-error" class="text-bad empty:hidden" role="alert">{error}</p>
    <button class="btn btn-main" disabled={busy || !password}>{busy ? 'Memeriksa…' : 'Masuk'}</button>
  </form>
</main>
