const zone = 'Asia/Jakarta';
const clock = new Intl.DateTimeFormat('id-ID', { hour: '2-digit', minute: '2-digit', timeZone: zone });
const dayTime = new Intl.DateTimeFormat('id-ID', { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', timeZone: zone });
const full = new Intl.DateTimeFormat('id-ID', { day: 'numeric', month: 'short', year: 'numeric', timeZone: zone });
const longDay = new Intl.DateTimeFormat('id-ID', { day: 'numeric', month: 'long', year: 'numeric', timeZone: zone });
const dayKey = new Intl.DateTimeFormat('en-CA', { timeZone: zone });
const digits = new Intl.NumberFormat('id-ID');

export const number = (n: number) => digits.format(n);

/** "14.20" today, "24 Des 14.20" this year, "24 Des 2025" before that. */
export function when(ms: number, now = Date.now()): string {
  if (!ms) return '';
  const day = dayKey.format(ms);
  const today = dayKey.format(now);
  if (day === today) return clock.format(ms);
  if (day.slice(0, 4) === today.slice(0, 4)) return dayTime.format(ms).replace(',', '');
  return full.format(ms);
}

/** The largest fitting unit: "42 detik", "12 menit", "3 jam", "5 hari". */
export function span(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return `${s} detik`;
  if (s < 3600) return `${Math.floor(s / 60)} menit`;
  if (s < 86400) return `${Math.floor(s / 3600)} jam`;
  return `${Math.floor(s / 86400)} hari`;
}

export const took = (ms: number) => (ms < 1000 ? `${ms} md` : ms < 60000 ? `${number(Math.round(ms / 100) / 10)} dtk` : span(ms));

/** Sizes on disk. */
export function bytes(n: number): string {
  if (n < 1024) return `${n} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let i = -1;
  do {
    n /= 1024;
    i++;
  } while (n >= 1024 && i < units.length - 1);
  return `${digits.format(n < 10 ? Math.round(n * 10) / 10 : Math.round(n))} ${units[i]}`;
}

/** Sorts names the way people count: "Kelas 2" before "Kelas 10". */
export const byName = (a: { name: string }, b: { name: string }) => a.name.localeCompare(b.name, 'id', { numeric: true });

export const clockOf = (ms: number) => clock.format(ms);

/** The heading over one day of a chat: "Hari ini", "Kemarin", "24 Desember 2026". */
export function dayName(ms: number, now = Date.now()): string {
  const day = dayKey.format(ms);
  if (day === dayKey.format(now)) return 'Hari ini';
  if (day === dayKey.format(now - 86_400_000)) return 'Kemarin';
  return longDay.format(ms);
}

/** Up to two first letters for an avatar, "" when the name has none. */
export const initials = (name: string) =>
  name.split(/\s+/).map((w) => /[\p{L}\p{N}]/u.exec(w)?.[0] ?? '').join('').replace(/^(.)(.).*$/u, '$1$2').toUpperCase();

/** A site the way it writes its own name: "TikTok", "YouTube". */
export const siteName = (s: string) => ({ tiktok: 'TikTok', youtube: 'YouTube' })[s] ?? s.replace(/^./, (c) => c.toUpperCase());
