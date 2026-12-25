import type { ChatLine } from './types.ts';

/** What a message without words is called. */
export const kinds: Record<string, string> = { image: 'Gambar', video: 'Video', audio: 'Audio', voice: 'Pesan suara', document: 'Dokumen', sticker: 'Stiker', sticker_pack: 'Paket stiker', album: 'Album', view_once: 'Pesan sekali lihat, isinya tidak ditampilkan', hidden: 'Isinya disembunyikan karena bisa berisi kata sandi', interactive: 'Tombol', list: 'Daftar pilihan', buttons: 'Tombol', template: 'Tombol', carousel: 'Kartu geser' };
export const brief = (m: ChatLine) => m.text || kinds[m.kind] || 'Pesan';
