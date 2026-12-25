export const states: Record<string, string> = {
  connected: 'WhatsApp tersambung',
  connecting: 'WhatsApp sedang menyambung',
  disconnected: 'WhatsApp putus',
  pairing: 'WhatsApp minta dipasangkan',
  logged_out: 'WhatsApp keluar',
  replaced: 'Sesi WhatsApp dipakai di tempat lain',
};
export const stateName = (state: string) => states[state] ?? (state || 'WhatsApp belum mulai');
