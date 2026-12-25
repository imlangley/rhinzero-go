import { session } from './session.svelte.ts';

export class ApiError extends Error {
  constructor(
    readonly code: string,
    message: string,
    readonly status = 0,
  ) {
    super(message);
  }
}

export interface CallOptions {
  /** Word typed for an irreversible action. */
  confirm?: string;
  /** Kept for a retry, so the server runs the change once. */
  key?: string;
  signal?: AbortSignal;
}

/** randomUUID is missing when the panel is opened over http at an IP. */
export const newKey = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), (b) => b.toString(16).padStart(2, '0')).join('');

const readWait = 20_000;

async function call<T>(method: string, path: string, body?: unknown, opts: CallOptions = {}): Promise<T> {
  const headers: Record<string, string> = {};
  if (method !== 'GET') headers['Idempotency-Key'] = opts.key ?? newKey();
  if (opts.confirm) headers['X-Confirm'] = opts.confirm;
  let payload: BodyInit | undefined;
  if (body instanceof FormData) payload = body;
  else if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    payload = JSON.stringify(body);
  }
  // A read that hangs is given up, so the page can offer a retry.
  const stop = new AbortController();
  const timer = method === 'GET' ? setTimeout(() => stop.abort(), readWait) : 0;
  const cancel = () => stop.abort();
  opts.signal?.addEventListener('abort', cancel, { once: true });
  let res: Response;
  let answer: { data?: unknown; error?: { code?: string; message?: string } } | null;
  try {
    res = await fetch('/api/v1' + path, { method, headers, body: payload, signal: stop.signal });
    answer = await res.json().catch((err) => { if (stop.signal.aborted) throw err; return null; });
  } catch (err) {
    if (opts.signal?.aborted) throw err;
    if (stop.signal.aborted) throw new ApiError('timeout', 'Server belum menjawab setelah 20 detik. Coba lagi.');
    throw new ApiError('offline', method === 'GET' ? 'Panel tidak terjangkau. Periksa sambungan Tailscale.' : 'Sambungan putus, jadi hasilnya belum pasti. Coba lagi aman, tidak akan jalan dua kali.');
  } finally {
    clearTimeout(timer);
    opts.signal?.removeEventListener('abort', cancel);
  }
  if (res.ok && answer) return answer.data as T;
  const code: string = answer?.error?.code ?? 'offline';
  if (code === 'signed_out') session.state = 'out';
  throw new ApiError(code, answer?.error?.message ?? `Server menjawab ${res.status}. Coba lagi sebentar.`, res.status);
}

export const get = <T>(path: string, signal?: AbortSignal) => call<T>('GET', path, undefined, { signal });
export const send = <T = unknown>(method: string, path: string, body?: unknown, opts?: CallOptions) => call<T>(method, path, body, opts);

/** Builds a query string without empty values. */
export function query(values: Record<string, string | number | undefined>): string {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(values)) if (v !== undefined && v !== '') q.set(k, String(v));
  const s = q.toString();
  return s ? '?' + s : '';
}
