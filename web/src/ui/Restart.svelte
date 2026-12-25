<script lang="ts">
  import { act, toast } from '../lib/actions.svelte.ts';
  import { get, send } from '../lib/api.ts';
  import type { About } from '../lib/types.ts';

  // The restart button, and the wait until the bot answers again.
  let { onback }: { onback?: () => unknown } = $props();
  let waiting = $state('');
  const pause = (ms: number) => new Promise((r) => setTimeout(r, ms));

  async function restart() {
    let before = 0;
    const ok = await act({ title: 'Restart bot?', detail: 'Bot mati sekitar 10 sampai 30 detik. Unduhan, obrolan AI, dan siaran yang sedang jalan ikut berhenti.', label: 'Restart', danger: true, done: 'Bot sedang dimatikan.', run: async (o) => { before = (await send<{ startedAt: number }>('POST', '/restart', undefined, o)).startedAt; } });
    if (!ok) return;
    waiting = 'Bot sedang dinyalakan ulang. Halaman ini menunggu sendiri.';
    for (const end = Date.now() + 120_000; Date.now() < end; ) {
      await pause(2000);
      try {
        if ((await get<About>('/about')).started !== before) {
          waiting = '';
          toast('Bot sudah menyala lagi.');
          onback?.();
          return;
        }
      } catch { /* still down */ }
    }
    waiting = 'Bot belum menjawab setelah 2 menit. Periksa lewat SSH.';
  }
</script>

{#if waiting}<p class="note" role="status">{waiting}</p>{:else}<button class="btn btn-bad" onclick={restart}>Restart bot</button>{/if}
