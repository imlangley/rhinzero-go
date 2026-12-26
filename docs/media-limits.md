# Batas media Rhinzero Go

Kebijakan lokal tahap 2. Sumber angka: [`internal/media/limits.go`](../internal/media/limits.go).
Semua batas inklusif. MB/GB desimal, KiB/MiB biner. Batas aplikasi bukan
jaminan bahwa provider, jaringan, atau perangkat menerima setiap file.

## Kiriman

| Jalur | Batas | Jika lewat |
| --- | ---: | --- |
| Gambar, audio (termasuk PTT), video/GIF di chat | 100.000.000 byte | Pilih dokumen **sebelum** kirim; pertahankan isi, MIME yang sesuai, nama, caption dan quote. Jangan ulang setelah hasil kirim ambigu. |
| Dokumen dari `[]byte` | 200.000.000 byte | Tolak sebelum upload. Ini pagar RAM, bukan batas dokumen WA. |
| Dokumen dari `io.Reader` | 2.000.000.000 byte | Wajib ukuran positif, tidak boleh lebih pendek/panjang dari deklarasi. Untuk unduhan CLI satu file, adapter produksi mengalirkan dokumen di atas 100 MB dari disk. |
| Status grup dan broadcast SWGC | Gambar/audio/video 100 MB; video 90 detik; teks 16 KiB | Tidak ada fallback dokumen. Baca durasi MP4 `moov/mvhd` lebih dulu, lalu `Seconds` bila perlu. Tolak jika keduanya tak tersedia. 90,5 detik tidak dibulatkan turun. |
| Broadcast chat dengan media terenkripsi | Sesuai jenis kiriman | Forward tidak bisa sekadar mengganti jenis media. Tolak sebelum target pertama dan minta sumber dokumen bila ukuran inline berlebih. |
| Stiker WebP | Statis 100 KiB, animasi 500 KiB dan 10 detik | Bukan gambar biasa; tidak jadi dokumen. Generator menghasilkan 512×512, sisi sumber lama tidak boleh melampaui 512 piksel. |

`100.000.001` byte adalah dokumen di jalur kirim chat biasa, bukan izin
memproses input sebesar itu di semua perintah. `.vhd` menerima video sampai
64 MiB (batas unggah RhinAPI `ai.video-enhance`), menolak yang lebih besar sebelum
diunduh, dan membaca hasil provider sampai 200 MB. Di V1 `e368ae3`, `helpers/Events/tools.js:456,476` membatasi input 50 MiB,
sedangkan `services/media/videoEnhancer.js:119-125` memiliki default 80 MiB.
Keduanya batas klien. Guard status
menambah validasi atas V1 `helpers/Events/group.js:1397` dan
`services/broadcast/broadcastService.js:460`, bukan menyalin batas dari V1.

## Pagar pemrosesan dan penyimpanan lokal

| Jalur | Batas | Alasan |
| --- | ---: | --- |
| API downloader dan galeri | 200 MB per file | API membaca satu hasil ke RAM. Galeri dapat menampung banyak file di disk; fallback ke yt-dlp tetap memakai batas galeri. Bila sebagian file terlalu besar, hanya file yang lolos dikirim. |
| Konversi FFmpeg | Input 64 MiB, hasil 100 MB | Input dapat hidup bersama decoder dan hasil. Batasi juga dimensi sebelum decode. |
| Filter, cwebp | 16 MiB | Salinan input dan frame hasil decode; jalur stiker dapat memakai FFmpeg bila input terlalu besar untuk cwebp. |
| Alat gambar RhinAPI (`.hd`, `.removebg`) | 32 MiB input, 32 MiB hasil | Satu file utuh di RAM per arah. `.pinkgreen` diolah FFmpeg di server dan tetap 16 MiB. |
| Gambar | Kirim dan alat gambar tanpa batas piksel; di atas 33.554.432 piksel hanya header yang dibaca dan pratinjau dilewati. Pengolahan di server (sticker, burik, pinkgreen) tetap terbatas | Byte terkompresi tidak membatasi alokasi frame. |
| Edit dan generate gambar RhinAI (`.edit`, `.aiedit`, `.aipreset`, `.txt2img`) | 16 MiB input; hasil sesuai `IMAGE_EDIT_MAX_OUTPUT_MB` (bawaan dan maksimal 16 MiB) | RhinAI menerima 25 MiB per gambar, tetapi base64 dan JSON-nya memakan beberapa kali ukuran file di RAM. |
| Batas unggah RhinAPI | Upload dan video 64 MiB, audio 16 MiB, cari anime 8 MiB | Dari `UploadMaxBytes` tiap kemampuan di RhinAPI; hasil gambar mengikuti `MaxMediaBytes` 32 MiB. |
| Vision / artefak AI | 8 MiB per gambar / 16 MiB per turn | Decode dan base64 / beberapa payload ditahan bersama. |
| Menu gambar / video / dokumen | 8 / 32 / 32 MiB | Decode, encode ulang atau retensi media menu di RAM. Batas dokumen ini hanya untuk lampiran menu. |
| Thumbnail | Sumber 1 MiB, JPEG 64 KiB | Decode dan salinan preview dalam protobuf. |
| Dokumen PDF | 16 MiB | Buffer penuh dan proses ekstraksi Poppler. |
| Search / probe anime | 16 / 8 MiB | Beberapa gambar bisa diambil bersamaan; probe dikirim sebagai satu buffer. |
| Media tool gambar/audio / stream event `.vhd` | 16 / 8 MiB | Buffer pemrosesan provider / data event, bukan byte hasil video. |
| Screenshot thum.io / render emojimix | 8 / 10 MiB | Respons gambar provider yang langsung diteruskan sebagai satu still inline. |
| TTS / gTTS | 16 MiB / 4 MiB per potongan, 16 MiB total | Hasil suara dan penggabungan audio ditampung di RAM. |
| Audio tersimpan / gambar cache status | 16 MiB masing-masing | Retensi terpisah dari kirim inline. |
| Pack | Impor WebP 1 MiB, suara 2 MiB, ZIP 128 MiB | Penyimpanan lama dan perakitan arsip dalam memori, bukan izin mengirim stiker melebihi batas. |
| Relay pesan / respons custom | 1 MiB / 256 KiB | Yang disalin atau disimpan adalah protobuf, bukan file media. Batas respons milik `store.MaxCustomResponseBytes`. |
| Kompresi gambar downloader | Target 16 MiB, input maksimal 64 MiB | Decode dan hasil memerlukan RAM bersamaan. JPEG valid di atas 64 MiB hingga 100 MB dapat dikirim utuh; PNG tidak dikompres ulang. Jika konversi tak memungkinkan, kirim dokumen asli. |
| Waveform voice note (PCM) | 8 MiB | Sekitar 4 menit 16 kHz mono; di atasnya waveform kosong dan audio tetap dikirim. |

## RAM, disk dan pesan gagal

Service memiliki `MemoryHigh` 400 MiB dan `MemoryMax` 512 MiB. Satu slot
`AcquirePayload`/`AcquireDownloadRAM` membatasi fase payload besar. Pembacaan
respons yang panjangnya tidak diketahui dan batasnya di atas 16 MiB memakai
file sementara sebelum alokasi sesuai ukuran. Upload WA besar memakai
`UploadReader`: ciphertext ditulis ke disk, bukan disimpan sebagai buffer kedua.
Sediakan ruang untuk sumber, file sementara terenkripsi dan hasil antara. Slot ini
bukan jaminan puncak RSS; ukur di lingkungan setara sebelum mengandalkan kapasitas.

`SizeError` memisahkan angka aman dari isi respons provider. Tampilkan ukuran dan
batas; bila baca dihentikan pada batas + 1, laporkan **setidaknya**, bukan ukuran
total palsu. Jika CLI menolak sebelum file tersedia tanpa menyertakan ukuran,
sebutkan bahwa ukuran tidak dilaporkan dan tampilkan batas yang berlaku.
`UsageError`, `FailureNote` dan kegagalan media tetap mengikuti hasil
kerja yang sebenarnya; pesan ukuran tidak mengubah tarif atau kebijakan refund.
