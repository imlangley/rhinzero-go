import type { Activity, LogLine } from './types.ts';

interface Events {
  storage: number;
  broadcast: { id: string };
  chat: { id: string };
  state: { whatsapp: string };
  activity: Activity;
  log: LogLine;
  signed_out: object;
}

export const live = $state({ connected: false });
const listeners = new Map<string, Set<(data: never) => void>>();
let source: EventSource | undefined;

/** Listens to one kind of live event until the returned function runs. */
export function on<K extends keyof Events>(name: K, fn: (data: Events[K]) => void): () => void {
  let set = listeners.get(name);
  if (!set) listeners.set(name, (set = new Set()));
  set.add(fn);
  return () => void set.delete(fn);
}

export function connect() {
  source?.close();
  source = new EventSource('/api/v1/events');
  source.onopen = () => (live.connected = true);
  source.onerror = () => (live.connected = false);
  for (const name of ['state', 'activity', 'log', 'storage', 'broadcast', 'chat', 'signed_out'] satisfies (keyof Events)[]) {
    source.addEventListener(name, (e) => {
      const data = JSON.parse((e as MessageEvent<string>).data) as never;
      for (const fn of listeners.get(name) ?? []) fn(data);
    });
  }
}

export function disconnect() {
  source?.close();
  source = undefined;
  live.connected = false;
}
