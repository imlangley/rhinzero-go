export const states: Record<string, string> = {
  connected: 'WhatsApp tersambung',
  connecting: 'WhatsApp sedang menyambung',
  disconnected: 'WhatsApp putus',
  pairing: 'WhatsApp minta dipasangkan',
  logged_out: 'WhatsApp keluar',
  stopped: 'Bot dimatikan',
  crashed: 'Bot mati mendadak',
  replaced: 'Sesi WhatsApp dipakai di tempat lain',
};
export const stateName = (state: string) => states[state] ?? (state || 'WhatsApp belum mulai');
