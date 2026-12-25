import { ApiError, newKey, send, type CallOptions } from './api.ts';

export interface Action {
  /** A question naming what is changed. Without it the action runs at once. */
  title?: string;
  /** What happens to whom. */
  detail?: string;
  label: string;
  /** Word to type before an irreversible action. */
  word?: string;
  danger?: boolean;
  done: string;
  run: (opts: CallOptions) => Promise<unknown>;
  /** Puts the old value back; offered for ten seconds. */
  undo?: (opts: CallOptions) => Promise<unknown>;
}

interface Toast {
  id: number;
  text: string;
  bad?: boolean;
  undo?: () => void;
}

export const ui = $state<{ toasts: Toast[]; ask: (Action & { finish: (ok: boolean) => void }) | null }>({ toasts: [], ask: null });
let nextToast = 1;

export function toast(text: string, more: Partial<Toast> = {}) {
  const id = nextToast++;
  ui.toasts = [...ui.toasts.slice(-2), { id, text, ...more }];
  setTimeout(() => dismiss(id), 10_000);
}

export const dismiss = (id: number) => (ui.toasts = ui.toasts.filter((t) => t.id !== id));

export const say = (err: unknown) => (err instanceof ApiError ? err.message : 'Ada yang gagal di panel. Muat ulang halaman.');

/** An answer that never arrived keeps its key: the server then runs it once. */
export const keepKey = (err: unknown) => err instanceof ApiError && (err.code === 'offline' || err.code === 'timeout');

export function finished(a: Action) {
  const undo = a.undo;
  toast(a.done, undo && {
    undo: () => {
      undo({ key: newKey() }).then(() => toast('Dikembalikan.'), (err) => toast(say(err), { bad: true }));
    },
  });
}

/** Runs an action, asking first when it has a title. Resolves to whether it ran. */
export async function act(a: Action): Promise<boolean> {
  if (a.title) return new Promise((finish) => (ui.ask = { ...a, finish }));
  try {
    await a.run({ key: newKey() });
    finished(a);
    return true;
  } catch (err) {
    toast(say(err), { bad: true });
    return false;
  }
}

export const confirmPassword = (password: string) => send('POST', '/session/confirm', { password });
