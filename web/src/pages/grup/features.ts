/** Switches offered for many groups at once, with the names the bot uses. */
export const features: [string, string][] = [
  ['ai', 'AI Otomatis'], ['mute', 'Senyapkan Bot'], ['onlyadmin', 'Khusus Admin'], ['welcome', 'Pesan Sambutan'], ['leave', 'Pesan Perpisahan'],
  ['autosticker', 'Stiker Otomatis'], ['autodownload', 'Unduh Otomatis'], ['antilink', 'Antitautan'], ['antibot', 'Antibot'], ['antitoxic', 'Filter Bahasa'],
  ['antidelete', 'Antihapus'], ['antitagall', 'Anti Sebut Semua'], ['antitagsw', 'Anti Tag Status'],
];

/** What a schedule does and how often. */
export const actions = { open: 'Buka grup', close: 'Tutup grup', none: 'Kirim pesan' };
export const kinds = { daily: 'setiap hari', weekly: 'setiap minggu', once: 'sekali' };
