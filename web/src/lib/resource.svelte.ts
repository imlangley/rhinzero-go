import { untrack } from 'svelte';
import { ApiError, get } from './api.ts';

export interface Resource<T> {
  readonly data: T | undefined;
  readonly error: ApiError | undefined;
  readonly loading: boolean;
  /** When data was last read, for "stale" notices. */
  readonly at: number;
  reload(): Promise<void>;
  set(data: T): void;
}

/** Reads path and reads it again when it changes. Old data stays visible when a refresh fails. */
export function resource<T>(path: () => string | null, everyMs = 0): Resource<T> {
  let data = $state.raw<T>();
  let error = $state.raw<ApiError>();
  let loading = $state(true);
  let at = $state(0);
  let current = '';
  let abort: AbortController | undefined;

  async function read(p: string) {
    abort?.abort();
    const mine = (abort = new AbortController());
    if (p !== current) {
      current = p;
      data = undefined;
    }
    loading = true;
    try {
      const next = await get<T>(p, mine.signal);
      if (mine.signal.aborted) return;
      data = next;
      error = undefined;
      at = Date.now();
    } catch (err) {
      if (mine.signal.aborted) return;
      error = err instanceof ApiError ? err : new ApiError('internal', 'Tampilan gagal membaca jawaban server.');
    } finally {
      if (!mine.signal.aborted) loading = false;
    }
  }

  $effect(() => {
    const p = path();
    if (p === null) return;
    untrack(() => void read(p));
    const seen = () => document.visibilityState === 'visible' && void read(p);
    const timer = everyMs ? setInterval(seen, everyMs) : 0;
    if (everyMs) document.addEventListener('visibilitychange', seen);
    return () => {
      document.removeEventListener('visibilitychange', seen);
      clearInterval(timer);
      abort?.abort();
    };
  });

  return {
    get data() { return data; },
    get error() { return error; },
    get loading() { return loading; },
    get at() { return at; },
    reload: () => (current ? read(current) : Promise.resolve()),
    set: (next) => (data = next),
  };
}
