# Ledger pembacaan v1 — 2026-11-25

## Mandat dan batas

Baca dan pahami seluruh perilaku v1 sambil mencatat, sebelum melanjutkan
implementasi Go. Sumber read-only: sibling `rhinzero`, baseline Git
`e368ae356a5617e95df90e0504532b4a91b7ea09`. Previous reading baseline
`a84d33fb8bbcc1d237c40eef5d3be90d007dde75` retained in historical lane notes.
Go baseline
`5164dbf550d6bff6eb6f72db7361f876ca26d15d`; dirty work kedua repo dipertahankan.
Tidak ada start bot, koneksi WhatsApp, deploy, commit/push atau penulisan DB
produksi dalam pekerjaan ini.

**Gerbang operator terbaru:** lanjutkan fase pemahaman sampai seluruh perilaku
v1 yang diperlukan untuk porting dipahami dan dicatat. Sebelum menerapkan
kode Go baru, berhenti dan minta konfirmasi operator. Catatan/research bukan
izin penerapan kode, start bot, deploy, commit/push atau migrasi data.

## Status yang berbeda

- **Inventoried:** path dilacak; bukan bukti isi sudah dibaca.
- **Partial:** hanya rentang eksplisit yang dibaca tanpa output terpotong.
- **Fully read:** seluruh baris versi ber-hash tersebut benar-benar dibaca.
- **Caller traced:** hubungan pemanggil dicatat; tidak otomatis end-to-end.
- **Test source read:** test dibaca sebagai kontrak, bukan berarti dijalankan.
- **Test executed:** hanya bila command dan hasil eksekusinya tercatat.
- **Device verified:** hanya observasi rendering/playback/reply pada perangkat.

Checkpoint lama berisi sejumlah hasil `read` yang terpotong. Itu navigasi atau
pembacaan parsial, **bukan** bukti fully read. Ledger baru tidak mewarisi klaim
full reading dari hasil tersebut, Graphify, build maupun test hijau.

## Artefak

- `inventory.tsv`: semua tracked path, kategori, jumlah baris, SHA256, status
  pembacaan dari records. Dibangkitkan ulang oleh `inventory.py`.
- `coverage.md`: hitungan status yang dapat direproduksi; bukan persen parity.
- `*-records.json`: rentang pembacaan aktual, hash versi, file catatan.
- `*-notes.md`: tanggung jawab, input/guard, caller, output/delivery,
   kredit/persistensi/recovery, temuan serta pertanyaan terbuka per batch.

Dari 2026-11-26 hanya `README.md`, `coverage.md`, `porting-contracts.md`,
`inventory.py`, dan `test_inventory.py` yang di-track. `inventory.tsv`,
`*-records.json`, `*-notes.md`, dan `reconciliation-notes.md` hanya ada di mesin
operator (git-ignored); inventory dibangkitkan ulang dengan `inventory.py` dari
sibling v1.

Dokumen lintas fitur: `porting-contracts.md` memetakan10surface v1 ke acceptance
dan urutan penerapan minimal; `reconciliation-notes.md` mengoreksi handoff lama
serta membedakan source defect/intentional behavior/incident hypothesis/gap Go.
Jika notes lane lama bertentangan, koreksi parent terbaru yang berlaku.

Checkpoint akhir pembacaan: **556file teks/128948baris dibaca penuh**, termasuk
**285test sources**,0partial/stale. Dua aset biner+generated lock inspected
terpisah (status inventoried ledger tidak dipalsukan menjadi fully-read).
**Source understanding selesai:** semua reading handoffs direkonsiliasi dan
oracle review terminal PASS. Berhenti meminta konfirmasi penerapan Go; source
review tidak otomatis menjadi izin Go atau bukti runtime/provider/device.
Final HEAD berubah1commit/2files; parent full reread+caller/test delta di
`delta-e368ae3-notes.md`, new-hash records preserve old reading evidence.

Konfigurasi lokal v1 sedang dirty: `toolkit/set/config.json`; ada `PRODUCT.md`
dan `toolkit/set/config.json.bak` untracked. Jangan membuka/copy konfigurasi
operator atau backup. Template konfigurasi dibaca dari Git baseline jika
diperlukan. Binary/font/image dicatat sebagai aset, bukan diklaim source read.
Lockfile dicatat terpisah sebagai dependency manifest generated; verifikasi
dependency tidak menggantikan pembacaan source runtime.

Windows: `py -3 plans/v1-reading/inventory.py`; alias `python` mengarah ke
Microsoft Store, tetapi launcher `py -3` tersedia tanpa install.

## Urutan dan ownership batch awal

1. Parent: boot `index.js`, connection lifecycle/send, normalisasi, dedupe,
   EventEmitter/dispatcher, init; lalu rekonsiliasi catatan.
2. Lane interactive: `helpers/interactive.js`, `helpers/interactive/**`,
   reaction dan sanitizer; catatan `interactive-*` saja.
3. Lane downloader: command/formatting dan seluruh `toolkit/downloaders/**`;
   catatan `downloader-*` saja.
4. Lane finance: `toolkit/credit/**`, `toolkit/db/**`, `toolkit/usr.js`,
   owner identity; catatan `finance-*` saja.

Maksimum tiga child aktif. Tidak ada lane yang menulis source v1/Go, inventory,
PROGRESS atau catatan lane lain. Parent menangani inventory dan integrasi
serial setelah terminal handoff.

## Kelanjutan wajib

Scope pembacaan AI/tool loop/persona; media/sticker/sound/pack/search/voice/
document; config/store/detector/cleanup; group/owner/profile/personal; AM/
broadcast/games; panel/observability; scripts/infra/docs/test **sudah selesai**.
Berikutnya konfirmasi operator, lalu target Go read→minimal diff→focused tests
per scope. Periksa baseline/hash jika source berubah, menjadi stale, bukan
otomatis mempertahankan klaim full. Provider/device gates terpisah.

Kekurangan v1 terbukti dipisah dari gap Go dan incident hypothesis. Coverage
dan source contracts mendukung gerbang pemahaman, bukan full implementation
parity. Perbaikan Go baru dilanjutkan setelah konfirmasi operator.
