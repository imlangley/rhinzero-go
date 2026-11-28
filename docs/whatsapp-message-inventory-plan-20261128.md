# Inventaris Pesan WhatsApp dan Rencana Konsistensi

Tanggal: 2026-11-28  
Baseline: branch `fix/caption-clean-20261128`, HEAD `6b20887`  
Status: inventaris statis dan rencana; belum mengubah perilaku runtime.

## Tujuan dan batas

Dokumen ini memetakan seluruh keluarga output WhatsApp yang ditemukan di Go, membedakan teks, media, metadata caption, interactive, event protokol, dan output otomatis. Ini dasar untuk perubahan UX berikutnya, bukan klaim bahwa setiap baris atau varian telah diuji pada perangkat.

Audit command membaca 35 file non-test di `internal/commands` dan jalur registrasinya. Audit runtime membaca file non-test `internal/app`, `internal/wa`, `internal/jobs`, `internal/groups`, `internal/dispatch`, dan `internal/credits`. Pemeriksaan sumber media/downloader mengonfirmasi alur caption serta transport di `internal/commands/search_cmds.go`, `downloader_cmds.go`, `downloader_caption.go`, `internal/wa/album.go`, dan `internal/wa/send.go`.

Teks dinamis bergantung pada input, konfigurasi, provider, database, atau model. Contoh dinamis di bawah adalah bentuk/template, bukan keluaran pasti. Log aplikasi bukan pesan WhatsApp. Pesan custom yang disimpan operator adalah payload operator, bukan copy bot tetap.

## Model pengiriman

| Permukaan | Perilaku aktual | Sumber utama |
| --- | --- | --- |
| Teks/reply | `Conversation` atau `ExtendedTextMessage`; quote disertakan hanya jika identitas sumber tervalidasi | `internal/app/adapter.go`, `internal/wa/send.go` |
| Kartu teks | Teks biasa dengan frame ASCII `╭─`, `│`, `╰─`; bukan komponen UI native | `internal/commands/ui_text.go` |
| Media | Image/video/audio/sticker/document dengan caption opsional, metadata, quote, PTT/GIF flags | `internal/wa/send.go`, `internal/app/adapter.go` |
| Album | Parent album lalu child media berasosiasi; caption berada pada child pertama | `internal/wa/album.go` |
| Interactive | Native list atau native-flow quick replies; teks penjelas sering dikirim terpisah lebih dahulu. Varian menu `default`/`linkpreview`/`catalog` dan `document` aktif; `location`, `interactive-product`, `interactive-order`, `rich` dikenali tetapi belum dikirim (jawaban jujur berupa teks, bukan pengiriman palsu) | `internal/wa/interactive/buttons.go`, `internal/commands/menu_cmds.go`, command callers |
| Mention/reaction | Mention memerlukan `MentionedJID`; reaction adalah proto tersendiri dan tidak tampil sebagai bubble teks | `internal/app/group_transport.go`, `internal/wa/send.go` |
| Rich HTML | HTML di dalam rich response, dengan teks fallback terpisah; operator mengonfirmasi render di WhatsApp Android dan Web desktop | `internal/wa/interactive/richhtml.go` |
| Event/status | Group status, perubahan grup, read receipt, typing, presence, revoke; sebagian tidak menghasilkan bubble. Operator mengonfirmasi group status render di Android dan Web desktop | `internal/app/group_status_transport.go`, `internal/app/adapter.go`, `internal/wa/client.go` |

## Inventaris output

### Command umum, pengaturan, dan owner

| Keluarga | Output yang dikirim | Sumber |
| --- | --- | --- |
| `.menu`, `.allmenu`, `.menuall` | Kartu ringkasan/kategori/perintah; native list/CTA/quick replies; varian dokumen/PDF/media; fallback teks untuk tipe yang belum tersedia. Varian aktif: `default`, `linkpreview`, `catalog` (degradasi: quote product buatan belum ada, media header saja), `document`. Varian dikenali tapi belum dikirim: `location`, `interactive-product`, `interactive-order`, `rich` | `internal/commands/menu_cmds.go`, `menu_media.go` |
| `.owner` | Proto kontak; fallback teks bila kontak tidak dikonfigurasi | `internal/commands/builtin.go` |
| `.about`, `.profile`, `.pricing`, `.affinity` | Kartu teks status, versi, kredit, paket, XP/tier dan statistik terkait | `internal/commands/builtin.go` |
| `.set`, pengaturan ephemeral | Kartu status + list/quick replies; hasil simpan atau error konfigurasi | `internal/commands/settings_cmds.go` |
| `.setthumb`, `.setvideo` | Teks sukses, reset, validasi, dan kegagalan | `internal/commands/menu_media.go` |
| `.d` / `.del` / `.delete` | Usage/error teks atau revoke pesan; revoke sukses tidak mengirim balasan teks | `internal/commands/builtin.go`, `internal/app/adapter.go` |
| `.listuser`, `.cekapikey`, `.statistic`, `.getcmd`, owner/config commands | Kartu atau teks berisi status, daftar, hasil operasi; beberapa hasil memuat identitas/angka dan perlu tetap dibatasi oleh authorization/privacy | `internal/commands/owner_cmds.go`, `operator_extra_cmds.go` |

### AI, dokumen, utilitas, dan konten

| Keluarga | Output yang dikirim | Sumber |
| --- | --- | --- |
| `.rhin`, reset chat, offline AI | Jawaban model berpotensi beberapa bubble; usage, ketersediaan, input gambar/audio, transkrip, dan error dikirim sebagai teks | `internal/commands/ai_cmds.go`, `internal/app/runtime.go` |
| `.txt2img`, `.imageedit` | Image dengan prompt/preset sebagai caption; validasi gambar dan error sebagai teks | `internal/commands/ai_cmds.go` |
| `.aipreset`, `.aiedit` | Teks daftar preset/edit atau petunjuk saat nama tidak dikenal | `internal/commands/ai_cmds.go`, `internal/ai/vision` |
| `.docinfo`, `.pdftext`, `.docask` | Ringkasan/hasil ekstraksi sebagai teks; jawaban panjang sebagai dokumen teks; status dan error teks | `internal/commands/document_cmds.go`, `internal/document` |
| `.tts`, `.voice`, `.gtts`, `.elevenlabs` | Katalog/usage/error teks lalu audio tanpa caption standar | `internal/commands/tts_cmds.go`, `util_cmds.go` |
| `.lyrics` | Kartu metadata lagu lalu lirik dalam teks | `internal/commands/util_cmds.go` |
| Upload, `.gitclone`, `.mediafire`, `.textdoc` | URL/teks atau dokumen; beberapa alur juga mengirim status teks | `internal/commands/util_cmds.go`, `download_extra_cmds.go`, `converter_cmds.go` |
| Maker, converter, media tools | Sticker, image, video/GIF, audio, atau dokumen; caption sering kosong, dengan usage/error terpisah | `internal/commands/maker_cmds.go`, `converter_cmds.go`, `media_tools_cmds.go` |
| `.game` | Daftar/petunjuk teks atau rich-HTML bubble; HTML memiliki fallback teks | `internal/commands/game_cmds.go`, `internal/wa/interactive/richhtml.go` |
| Custom responses | Teks/media/proto yang disimpan operator; ack, daftar, edit, delete sebagai teks | `internal/commands/custom_cmds.go`, `internal/app/runtime.go` |
| Audio data | Ack, daftar, dan hasil hapus data audio sebagai teks | `internal/commands/audio_data_cmds.go` |

### Pencarian gambar dan downloader

| Keluarga | Output yang dikirim | Caption / detail |
| --- | --- | --- |
| `.pin` / Pinterest | Native album multi-image melalui adapter aktif; jika pre-send album gagal, sequential image fallback; quick replies `Sebelumnya`/`Lagi` dikirim sebagai bubble interactive terpisah | Caption pertama menggabungkan query dan rentang rencana (`hasil "<query>" · gambar X-Y dari N`); judul/provider body dapat ikut tampil. Saat ini handler mengisi judul buatan `Pinterest #N`, sehingga renderer menampilkannya. |
| Google image, Danbooru, Safebooru, Waifu, Neko, Openverse, Pixiv, anime/image/video search | Image/video/sticker, caption metadata provider, no-result/usage/NSFW gate; sebagian keluarga menambah quick replies terpisah | `resultCaption` memakai judul provider atau fallback `<provider> #N`, serta body; tidak menyertakan URL sumber. Album menaruh caption gabungan hanya pada gambar pertama. |
| Downloader video/audio/image/document dan platform alias (`yt`, `ig`, `tt`, `fb`, `x`, dll.) | Media satu item, gallery beruntun/album, reaksi antrean `⏳`/`✅`/`❌`, serta teks validasi/kegagalan | `buildDownloadCaption`: kartu metadata platform, File, Uploader, Views, Likes, Duration, Uploaded, Format, Size, dan Source bila tersedia; field opsional; maksimum 1500 rune. Gallery multi-item memberi caption hanya pada item pertama. Metadata tetap dibutuhkan dan bukan bagian dari penghapusan label Pinterest image-source. |
| Spotify, MediaFire, GitHub clone, `.ytdl` | Kartu/teks track dan media audio, dokumen, picker/usage/error sesuai jalur | `internal/commands/download_extra_cmds.go`, `downloader_cmds.go` |

Keputusan transport: album WhatsApp tidak dapat membawa pager dalam bubble album yang sama. Implementasi album sudah aktif melalui `waAdapter.SendAlbum`; parent album tidak membawa caption, caption ada pada media child dan pola aplikasi saat ini menaruhnya pada child pertama. Bentuk terdekat ialah album dengan ringkasan caption pada item pertama, disusul bubble quick-reply pager. Caption album memuat rentang rencana; image-search dapat melewati item yang gagal disiapkan, jadi rentang tidak selalu sama dengan jumlah terkirim. Album yang sudah mengirim parent/child sebagian tidak boleh dikirim ulang; hasil parsial menjadi error. Operator mengonfirmasi album render di WhatsApp Android dan Web desktop.

Perbedaan caption transport yang terlihat: image/video/document mendukung caption di proto; audio tidak. Jalur audio metadata yang tidak punya `CaptionedAudioMessenger` mengirim teks lebih dulu, lalu audio sebagai dua pesan. Captioned document dapat menjadi satu pesan; fallback mengirim teks lalu dokumen. Adapter hidup mendukung `SendAlbum` dan `SendDocument`, jadi jangan menyimpulkan album selalu sequential atau MP3 document tidak tersedia dari komentar lama.

Variasi image-search: `.pin` memakai album + pager; `.pinvid` mengirim video satu per satu, caption per item, tanpa album/pager; `.gis` mengirim satu image tanpa caption. `getpp`/`getppgc` mengirim image tanpa caption dan tanpa quote. Downloader caption berbeda: search sengaja tidak menampilkan URL source; downloader menyertakan source metadata bila tersedia.

### Grup, broadcast, profil, dan administrasi

| Keluarga | Output yang dikirim | Sumber |
| --- | --- | --- |
| Group/admin/moderation commands | Ack/error/usage, pengaturan, jadwal, daftar grup/member/admin, invite detail, serta image profil; `.tagall`/`.hidetag` mengirim mention asli | `internal/commands/group_cmds.go`, `group_extra_cmds.go`, `group_blacklist_cmds.go`, `badword_cmds.go` |
| `.swgc` / `.upswgc` | Group status protocol payload lalu teks ack | `internal/commands/group_status_cmds.go`, `internal/app/group_status_transport.go` |
| `.broadcast` | Kartu per langkah, native picker/quick replies, progress/report; pesan broadcast berupa teks atau media dengan footer owner/mention; group-status mode memakai payload status | `internal/commands/broadcast_cmds.go` |
| AFK, warnings, join-gate, antidelete | Reply warning/AFK/access notice; AFK tag limit juga DM; antidelete mengirim notice dan forward clone | `internal/app/runtime.go`, `internal/groups/group_features.go`, `internal/app/antidelete.go` |
| Welcome/leave | Teks dengan mention asli, image + caption, link preview, order/product rich payload, atau audio tambahan sesuai config | `internal/app/welcomer.go`, `welcome_audio.go` |
| Reminder/schedule | Reminder DM; pesan schedule grup verbatim; open/close schedule berupa event konfigurasi grup tanpa bubble | `internal/jobs/reminders.go`, `group_schedules.go`, `internal/app/scheduled_delivery.go` |
| Runtime gate/failure | Guard, `UsageError`, refund/failure, busy/backpressure, mode/join gate, AI offline text; beberapa guard/mute/blacklist sengaja diam | `internal/dispatch/guards.go`, `internal/app/runtime.go` |
| WA service events | Tolak panggilan + teks; block notice; status reactions dan read receipts; typing/presence/read ticks bukan bubble | `internal/wa/client.go`, `internal/dispatch/presence.go`, `internal/app/runtime.go` |

### Output visual/protokol tanpa teks biasa

- Native list/quick replies, CTA URL, rich HTML, contacts array, sticker-pack card.
- Image/video/audio/sticker/document dan album parent-child association.
- Reaction emoji, revoke/unsend, forwarded flag, mention JIDs, quote context, ephemeral expiration stamp.
- Group status V2 dan status link preview; native group open/close, kick, promote/demote, leave, profile photo.
- Typing indicator, read receipts, online presence, call reject/block. Semua ini terlihat sebagai affordance/event client, bukan teks chat.

## Ketidakseragaman yang ditemukan

1. `uiCard` adalah frame teks biasa; banyak keluarga masih mengirim copy tanpa frame atau memakai heading manual.
2. Bentuk header dan bullet bercampur: uppercase/lowercase, `-`, `·`, nomor, `>`, checkbox, emoji reaksi. Ini observasi untuk desain, bukan larangan otomatis pada syntax atau konten pengguna.
3. Bahasa campur Indonesia informal/formal dan label English (`File`, `Uploader`, `Duration`, `Size`). Spasi awal/akhir masih muncul di sejumlah literal.
4. Kartu menu/pengaturan/broadcast sering mengirim teks dulu, lalu interactive bubble. Search pager juga selalu terpisah dari album.
5. Beberapa output mengandung data sensitif/target khusus. Balance, detail personal, identitas owner/member, link grup, dan konten antidelete perlu mempertahankan guard dan kebijakan privacy; penyatuan format tidak boleh memperlebar audience.
6. Operator mengonfirmasi album, group status, dan rich HTML sudah render di WhatsApp Android dan Web desktop. Native pack, menu/pager interactive, caption serta preview masih perlu bukti terpisah.

## Rencana pemakaian interactive

Gunakan native list untuk pilihan panjang/berkategori dan quick replies untuk 2-3 aksi langsung. Jangan ubah teks bebas, output data, atau perintah berisiko tinggi menjadi pilihan palsu. Interactive harus memanggil command ID terdaftar lewat dispatcher yang sama; authorization, validasi, charging, dan confirmation tetap berlaku.

### Fake quote (quoted konteks buatan)

V1 mengirim menu interaktif dengan `contextInfo.quotedMessage` palsu berisi `productMessage`/`orderMessage`/`locationMessage` buatan (`others.js:431-720`), sehingga bubble tampil sebagai kartu produk/order/lokasi lalu membawa picker di bawahnya. Submenu kategori (`--content`) juga memakai fake quote order pada teks daftar command (`others.js:341-370`). Go belum punya jalur ini: builder list saat ini (`interactive/buttons.go`) tidak menulis `ContextInfo` pada interactiveMessage, dan hanya mempersiapkan `header.media` image/video/document.

Operator memutuskan (2026-11-28): port fake quote + submenu; data v1 dianggap tersedia. Prasyarat yang sebelumnya dianggap blocker tidak berlaku lagi: koordinat location sudah ada di config, identitas produk dan pesan produk asli tersedia, token order dipakai seperti v1 (`crypto.randomBytes(32)` base64, `global.js:104`). Varian `rich` dikeluarkan dari scope.

Fake quote bisa ditambahkan dengan menyetel `interactiveMessage.contextInfo` pada envelope list yang ada, berisi product/order/location buatan dengan `jpegThumbnail` dari thumbnail menu tersimpan (bukan identitas asli orang lain; participant pakai placeholder `0@s.whatsapp.net` seperti v1).

View-once tidak wajib. v1 mengirim seluruh varian menu fake-quote sebagai bare `interactiveMessage` lewat `sendContent` (`connection/send.js:158-198`; pemanggilan menu `others.js:627/680/714/791`), tanpa wrapper viewOnceMessage. Di Go kedua shape sudah terbukti render di device operator: bare (quick replies pager/`.set`) dan wrapped view-once (menu list PR #12). Untuk fake quote menu ikuti v1: bare interactiveMessage + `contextInfo` di dalamnya; builder `BuildNativeFlowQuickReplies`/`needsBizNode` sudah menangani bare. Uji perangkat tetap per varian, tetapi bukan karena view-once — karena quoted product/order di envelope interactive belum pernah dikirim Go.

### Album vs carousel dan opsi switcher

Perbedaan: album (`wa/album.go`, `AlbumMessage` parent + child berasosiasi) mengirim media mentah bergrup tanpa aksi per item; carousel (`interactiveMessage.carouselMessage.cards`, whatsmeow `InteractiveMessage_CarouselMessage` sudah ada di pin) mengirim kartu swipe dengan header media + body + tombol native-flow per kartu. v1 memakai carousel untuk hasil image search (kartu per gambar + tombol `Source` cta_url + `Next` di kartu terakhir, `search.js:100-159`) dan gallery downloader (`downloader.js:187`).

Operator memutuskan (2026-11-28): carousel jadi **opsi** pengganti album, bukan penggihan paksa. Bentuk: capability seam `CarouselMessenger` paralel dengan `GalleryAlbumMessenger`, pemilih per perintah/config; default tetap album (terbukti render di perangkat operator), carousel opsional untuk image-source batch. Karena kartu carousel bawa tombol per item (Source/Next), pager quick-reply terpisah bisa dihilangkan saat mode carousel aktif — navigasi Next pindah ke kartu terakhir.

Prasyarat implementasi (semua sudah ada di repo):
- Node `<biz interactive native_flow>`: `interactive.InteractiveAdditionalNodes` sudah menginjeksi untuk interactiveMessage; `needsBizNode` perlu diperluas cek `msg.InteractiveMessage.GetCarouselMessage() != nil` (bare carousel-only tidak terdeteksi saat ini karena field `InteractiveMessage` memang sudah non-nil — verifikasi unwrap, bukan asumsi).
- Upload header per kartu: `PrepareMediaLeaf` (image/video) sudah ada di `waAdapter`; kartu carousel butuh leaf image/upload + `hasMediaAttachment` per kartu seperti `uploadCardMedia` v1.
- Builder baru di `internal/wa/interactive` yang membangun `carouselMessage{cards, messageVersion:1}`; ikuti pola bare (tanpa view-once wrapper) sesuai keputusan fake quote; v1 memakai view-once untuk ini, jadi kalau bare gagal render, fallback ke view-once hanya dengan bukti perangkat.
- Partial/dedupe: carousel satu stanza (berbeda dari album parent+children), jadi gagal = tidak ada yang terkirim; aman di-retry sequential tanpa risiko duplikasi parent/child.
- Caption/batas: body bubble memuat ringkasan query/rentang yang sama dengan kontrak caption batch; jumlah kartu ikuti `search.MaxAmount`; tetap tanpa `description` pada row/tombol.

Risiko render: v1 membungkus carousel dalam view-once (`search.js:146-158`) dan Go belum punya bukti perangkat untuk bare carousel; operator sudah mengonfirmasi album/status/rich HTML, tetapi belum carousel. Uji perangkat wajib sebelum jadi default.

### Thumbnail default

Operator menetapkan thumbnail default menu sebagai `assets/thumbnail.jpg` (file di-copy 2026-11-28, operator-local: git-ignored seperti font). Pola v1 (`others.js:9-26`): file lokal lebih dulu, fallback URL config (`menu.thumbnailUrl`) dengan bound 1 MiB/15s/content-type image, cache proses; gagal = header teks saja, tanpa payload palsu. Go mengikuti pola ini: file lokal `assets/thumbnail.jpg` + fallback URL config, dipakai untuk header media menu (`default`/`linkpreview`/`catalog`), quoted product/order/location buatan, dan submenu `--content`. Header media tetap lewat `PrepareMediaLeaf`/upload normal; `jpegThumbnail` quoted boleh memakai byte thumbnail langsung (field proto memang jpeg bytes). Font meme `data/impact.ttf` juga sudah di-copy ke repo root (tetap git-ignored karena lisensi Microsoft; runtime load path tidak berubah).

| Prioritas | Fitur/flow | Surface yang disarankan | Nilai fungsional |
| --- | --- | --- | --- |
| Sudah ada, rapikan | `.menu` dan picker kategori | List kategori dengan section; quick replies `Kontak owner`/`Semua perintah`; CTA kanal hanya jika URL valid | Navigasi command tanpa mengetik ulang; hindari mengirim summary penuh terpisah bila list sudah memberi konteks cukup, kecuali dibutuhkan sebagai fallback |
| Sudah ada, rapikan | `.set` hub dan ephemeral | List section per setting/scope; quick replies untuk toggle sederhana | Tampilkan nilai aktif di title, ID jalankan command tepat; compound policy tetap teks karena satu toggle ambigu |
| Sudah ada, rapikan | `.broadcast` | List target + multi-pick flow; quick replies mode/konfirmasi | Mengurangi command bertahap; preview dan konfirmasi eksplisit wajib sebelum fan-out |
| Sudah ada, rapikan | Image-source pager | Quick replies `Sebelumnya`/`Lagi` setelah album | Navigasi halaman stateless; jangan klaim jumlah aktual lebih besar dari hasil terkirim |
| Sudah ada, audit usability | `.ytdl` format picker | Quick replies untuk pilihan format yang sedikit, list jika pilihan bertambah | Pilih output sebelum download; pertahankan validasi URL/jenis media dan teks fallback |
| Kandidat kuat | `.on` / `.off` fitur grup dan `.antilink`/`.antitoxic` mode | List feature/mode; quick replies on/off pada item terpilih | Banyak opsi finite dan sering dipilih; jalankan guard admin/bot-admin yang sama. Aksi kick/remove tidak boleh langsung dipicu dari picker tanpa konfirmasi yang sudah ada |
| Kandidat kuat | `.schedule` daftar dan aksi jadwal | List jadwal dengan section `Mingguan`/`Sekali jalan`, `highlight_label` untuk jumlah; quick replies hanya untuk aksi non-destruktif yang valid | Memudahkan inspeksi/pilih record; create/edit tetap butuh input waktu/pesan bebas. Delete perlu tahap konfirmasi |
| Kandidat kuat | `.remind list` dan `.checklist list` | List item dengan judul ringkas dan ID di action; quick reply `Selesai` hanya setelah item dipilih | Cocok untuk memilih record; teks bebas add tetap command-driven. Data personal tidak boleh diposting ke grup; pertahankan DM owner-scoped |
| Kandidat bersyarat | `.voice list`, `.aipreset`, `.aiedit`, `.pack list/send` | List pilihan terbatas/paginasi; quick reply untuk aksi item terpilih | Mengubah katalog menjadi pilihan yang bisa dieksekusi; cek batas row dan jangan expose preset tersembunyi/NSFW tanpa guard |
| Kandidat menu fake quote | Varian menu `interactive-product`, `interactive-order`, `location`, `catalog` (quoted product), submenu `--content` (fake quote order pada teks daftar command) | Interactive list yang sama + `contextInfo.quotedMessage` buatan (product/order/location) + thumbnail default | Meniru tampilan kartu produk/order/lokasi v1; identitas tetap placeholder (`0@s.whatsapp.net`), tanpa data orang asli; perlu device QA per varian. Varian `rich` dikeluarkan dari scope (keputusan operator 2026-11-28) |
| Tetap teks/input bebas | `.rhin`, `.img2prompt`, `.transcribe`, `.lyrics`, `.docask`, `.setrespon`, `.broadcast` isi/footer, prompt search, jadwal/reminder baru | Tidak cocok untuk list; pertahankan teks/input | Konten utama berupa prompt, query, atau data panjang yang tidak bisa direpresentasikan sebagai pilihan finite |
| Perlu konfirmasi terpisah | `.kick`, `.ban`, `.blacklist`, `.delete`, `.resetcredit`, owner/config changes | Jangan tambahkan tombol aksi langsung pada daftar umum. Jika kelak dibuat flow, pilihan target harus diikuti preview + konfirmasi eksplisit | Mencegah tindakan destruktif dari tap tak sengaja; izin/provenance tetap fail-closed |

### Field native interactive

Pakai field berdasarkan fungsi, bukan mengisi semua dengan teks dekoratif. Jangan emit `description` atau `desc` pada row.

| Field | Penggunaan yang disarankan |
| --- | --- |
| Header `title` | Nama konteks/fitur yang sedang dipilih; singkat dan stabil |
| Body `text` | Instruksi satu langkah atau konteks pilihan; bukan duplikasi seluruh fallback card |
| Footer `text` | Brand atau batasan singkat yang membantu; kosong bila tidak menambah informasi |
| List button `button_title` / bottom-sheet `list_title` | Label aksi jelas seperti `Pilih kategori` atau `Pilih pengaturan`; keduanya konsisten |
| `sections[].title` | Kelompok semantik: kategori, status, scope, jadwal |
| `sections[].highlight_label` | Ringkasan nyata seperti jumlah item/kategori atau state terpilih hanya bila benar-benar akurat; bukan badge dekoratif |
| `rows[].title` | Label tindakan + nilai penting (mis. `Preview tautan · Aktif`); muat inti di satu baris |
| `rows[].id` | Command lengkap, terdaftar, tervalidasi, dengan argumen eksplisit; jangan masukkan secret atau data pribadi yang tidak perlu |
| Native-flow quick reply | Label aksi pendek + command ID; maksimal pilihan yang benar-benar membantu |
| CTA `text` + `url` | Hanya tautan absolut http(s) tepercaya yang memang dikonfigurasi |
| Header media | Thumbnail/media hanya jika menjadi konteks pilihan; jangan unggah ulang aset dekoratif |
| Bottom-sheet `in_thread_buttons_limit`, `divider_indices` | Pertahankan nilai proto yang kompatibel; ubah hanya berdasar device QA, bukan untuk sekadar “memakai” field |

Persyaratan semua interactive baru: teks fallback tetap tersedia bila payload tidak dikirim/render; list rows hanya `title` + `id`; state diambil dari snapshot saat render; ID melalui router normal; build/send failure setelah fallback tidak boleh membuat sukses palsu atau aksi ganda. Batas jumlah row/section dan panjang label harus diuji terhadap builder/client, bukan diasumsikan.

## Kontrak desain yang diusulkan

Ini kontrak kerja untuk tahap implementasi berikutnya, bukan perubahan kode pada dokumen ini.

1. Pertahankan frame ASCII yang disepakati: `╭─ *HEADING*`, `│ row`, `╰─`; formatting native WhatsApp boleh menambah bold/italic/monospace, tidak mengganti frame.
2. Teks penjelas dan data pendukung media ditempatkan pada caption bila payload mendukung caption. Audio tidak punya caption field; dokumentasikan teks-plus-audio sebagai dua pesan kecuali jalur lain memberi dukungan nyata. Jangan duplikasi caption dan bubble teks tanpa alasan batas transport.
3. Untuk image-source batch: caption album pertama berisi query/rentang ringkas, tanpa sumber per item, tanpa baris `dilewati`, dan tanpa judul sintetis seperti `Pinterest #1`. Jika query kosong, hilangkan fakta query; jangan membuat metadata provider.
4. Downloader tetap memakai metadata normal yang tersedia. Jangan menghapus platform, judul/file, uploader, durasi, views, format, atau ukuran sebagai efek samping perbaikan image-source.
5. Interactive yang tidak dapat melekat pada media/album tetap dikirim sebagai bubble tersendiri. Bila teks pengantar dibutuhkan, ia harus menyatakan aksi/pilihan, bukan mengulang detail caption.
6. Pertahankan quote, mention asli, authorization, privacy, refund/outcome, dan batas data. Jangan mengarang identitas, provenance, alasan gagal, metadata, atau hasil provider.
7. Tampilkan error/no-work melalui `dispatch.UsageError`/kontrak bersama yang ada; satu hint, tanpa sukses palsu atau command-count palsu.
8. Terapkan rencana interactive di atas berdasarkan prioritas; field header/body/footer/section/highlight/title/id/button/CTA digunakan hanya jika fungsional, tanpa `description`/`desc`.

## Rencana implementasi bertahap

| Tahap | Scope | Bukti penerimaan |
| --- | --- | --- |
| 0. Keputusan | Tinjau kontrak desain di atas; user menyetujui format akhir sebelum kode berubah | Persetujuan eksplisit untuk batas scope bila perubahan akan menyentuh caption provider asli atau keluarga selain Pinterest |
| 1. Image-source | Hapus `Title: Pinterest #N` buatan dan cegah fallback sintetis provider pada jalur Pinterest; pertahankan title/body asli bila benar-benar disediakan provider | Tes `resultCaption`/`batchCaption` serta tes Pinterest album dan fallback sequential; tidak ada `Pinterest #N`, query/rentang tetap satu caption pertama |
| 2. Caption batch | Pastikan hasil caption album/sequential konsisten, pager tetap bubble terpisah, dan kegagalan prepare/partial-send tidak menyebabkan duplikasi atau klaim count palsu | Tes album dan fallback; assert payload, caption, jumlah kirim, serta partial error |
| 3. Downloader guard | Tidak mengubah metadata downloader; verifikasi regresi khusus caption video/audio/document/gallery dan batas 1500 rune | `downloader_resolver_caption_test.go` dan tes caption terkait tetap lulus |
| 4. Konsistensi copy bertahap | Prioritaskan keluarga teks berulang (guard/status, group, menu/settings), tanpa rewrite massal atau perubahan semantik/privasi | Golden/focused tests pada keluarga tersentuh; audit diff terhadap caller dan exact output |
| 5. Interactive | Audit/revisi `.menu`, `.set`, `.broadcast`, pager, `.ytdl`; implementasikan kandidat group settings, schedules, reminder/checklist hanya setelah scope disetujui | Test command ID/authorization/fallback/partial send, batas row, payload tanpa description |
| 6. Fake quote menu | Tambah `contextInfo.quotedMessage` buatan (product/order/location) + thumbnail default pada interactive list; varian `interactive-product`, `interactive-order`, `location`, `catalog`, submenu `--content` dengan token order acak seperti v1; `rich` di-scope-out. Thumbnail: file lokal `assets/thumbnail.jpg` lebih dulu, fallback URL config (bound 1 MiB/15s/image). Kirim bare `interactiveMessage` seperti v1, tanpa wrapper view-once | Tes payload contextInfo/row tanpa description; uji perangkat per varian (quoted product/order pada interactive belum pernah dikirim Go) |
| 7. Device QA tersisa | Uji WhatsApp Android/Web desktop untuk native list/quick replies, caption single image, video/audio metadata, native pack, CTA dan preview; album/status/rich HTML sudah dikonfirmasi operator | Catat hasil per platform dan varian; konfirmasi operator untuk item existing bukan bukti semua interactive |

### Gate untuk perubahan kode

- Sebelum implementasi: baca ulang caller/helper terkait, `git status`, diff pada file sentuh, lalu pastikan acceptance tahap 0.
- Perubahan sempit image-source: `gofmt` pada file sendiri, `go test ./internal/commands -run 'Search|Pinterest|Album|Caption'` (sesuaikan nama test aktual), `git diff --check`.
- Setelah semua perubahan disetujui dan direkonsiliasi: gate repo sesuai `AGENTS.md` (`go build ./...`, `go vet ./...`, `go test -count=1 -shuffle=on ./...`, `golangci-lint run`, `git diff --check`). Tidak ada deploy/device test tanpa instruksi dan bukti aktual.

## Belum dipastikan

- Audit ini statis. Tidak ada service, akun WhatsApp, atau device yang dijalankan untuk dokumen ini.
- Operator mengonfirmasi album, group status, dan rich HTML render di WhatsApp Android dan Web desktop. Menu/pager native, sticker-pack, CTA/list, preview, serta caption jenis media lain belum dikonfirmasi di dokumen ini.
- Varian menu `location`, `interactive-product`, `interactive-order` belum dikirim di Go; jawaban sekarang berupa teks jujur, bukan payload palsu. Operator memutuskan fake quote + submenu diporting (koordinat/identitas produk dianggap tersedia, `rich` scope-out); v1 membuktikan fake quote menu dikirim bare interactiveMessage tanpa view-once, tetap uji perangkat per varian karena kombinasi quoted+interactive belum pernah dikirim Go.
- Thumbnail default `assets/thumbnail.jpg` sudah di-copy (35 KB, operator-local git-ignored) dan `data/impact.ttf` juga di-copy (git-ignored lisensi; runtime path tidak berubah). Pola v1 lokal-file dulu lalu fallback URL config dengan bound. Implementasi mengikuti keputusan itu.
- Caption image-source saat ini menggabungkan judul fallback dan ringkasan batch; keputusan apakah judul fallback hilang untuk semua provider atau hanya Pinterest perlu persetujuan sebelum memperluas scope.
- Metadata downloader dapat menyertakan source URL; caption audio dapat memerlukan dua pesan; album child index memiliki bukti proto, tetapi rendering child/order tetap perlu uji device.
- Audit menemukan komentar lama yang menyatakan adapter live belum mendukung album/document; implementasi aktual mendukung keduanya. Komentar itu tidak diubah dalam scope dokumentasi ini.
- Output dinamis pihak ketiga dan pesan custom dapat berisi nilai yang tidak bisa diringkas sebagai literal tetap.
- Risiko privacy yang sudah tercatat pada audit runtime (mis. antidelete ke seluruh grup, invite link, metadata welcome, status activity, teks finansial di grup) bukan bagian dari refactor copy; jangan mengubahnya tanpa keputusan scope terpisah.
