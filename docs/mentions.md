# Mention aktif dan kutipan pasif WhatsApp

Gunakan [`internal/mention`](../internal/mention/mention.go) **setelah** menentukan
siapa yang boleh disebut. Paket ini memformat identitas, bukan sumber izin,
keanggotaan, pemetaan PN/LID, kunci data, atau dasar penagihan.

## Kontrak

- `Canonical` menerima JID personal eksplisit. `628111:7@s.whatsapp.net` menjadi
  `628111@s.whatsapp.net`, `12345:2@lid` menjadi `12345@lid`. Tolak angka telanjang,
  grup, broadcast dan newsletter. LID bukan nomor telepon. Dua namespace dengan
  digit sama bukan bukti orang yang sama. Gunakan pasangan dari stanza/roster
  terverifikasi di chat bersangkutan, bukan konversi digit.
- `Spans` mengenali rentang token di teks, bukan izin mengirim. AI memeriksa
  kandidat numerik terhadap roster dan tidak mengaktifkan mask atau suffix model.
- **Aktif:** `Token` menulis `@12345` di teks, `Targets` menaruh `12345@lid` di
  `ContextInfo.MentionedJID` pada pesan yang sama. Bukan `@12345@lid`, nama yang
  ditebak, atau `@6281****89`. `Targets` mempertahankan urutan pertama per JID
  kanonik; `Visible` mencocokkan token utuh, bukan substring. Token telanjang
  yang ambigu antar-namespace tidak memilih keduanya. Email, URL, kode dan
  nomor tersamar bukan izin ping. Klien WhatsApp menentukan nama yang terlihat.
- **Tersembunyi:** hanya `.h`/`.hidetag` dari envelope grup dengan chat dan ID
  perintah yang cocok boleh mengirim target tanpa token terlihat. Pakai anggota
  grup saat ini, bukan daftar mention kutipan. Tidak ada relay media baru.
- **Pasif:** `Passive` mengganti token yang dikenali dengan `anggota`, termasuk
  JID personal, `@` diikuti 5–20 digit, dan token pendek/opaque yang dikenali
  dari metadata sumber. Untuk teks salinan, ambil `ingest.MentionedJIDsOf` dari
  sumber sebelum membuang konteks; jangan menyalin daftar itu ke tujuan. Nama
  yang tersedia boleh dipakai melalui `Label`; jangan cetak LID atau menyamarkan
  nomor sebagai tag. Angka biasa, email, URL dan contoh kode bukan sasaran.
- `wa.QuoteContextInfo` menyertakan ID dan participant kutipan. **Teks kutipan
  tetap persis seperti aslinya**; jangan diganti `anggota`. Pada **salinan**
  saja, konteks lama (status, kutipan bersarang) dihapus, lalu hanya mention yang
  terlihat di teks kartu itu sendiri yang disimpan di `ContextInfo` kutipan agar
  klien menggambar `@nama`. Mention tersembunyi (hidetag) tidak ikut, dan
  `MentionedJID` pesan keluar tetap kosong kecuali pemanggil mengisinya.
  Jika kedalaman tidak aman gunakan placeholder kosong. Participant bukan tag.

## Audit jalur keluar

Path relatif ke `internal/`. Kolom tes memuat contoh nama atau prefiks tes Go.

| Jalur | Implementasi dan batas | Bukti lokal |
|---|---|---|
| Reply teks, media, stiker, termasuk kasus iPhone | `app/adapter.go` memilih sumber sesuai chat/ID; `wa/send.go` membersihkan quote tanpa mengubah inbound. `ReplyText` biasa tidak memindai isi untuk membuat ping. | `TestReplyAndStickerQuoteDoNotRetagLID`, `TestReplyContextInfo*` |
| Reply dengan mention sendiri | `app/group_transport.go` menyaring target aktif, lalu menambahkan hanya ID, participant dan quote bersih. | `TestSendMentionsMatchesVisibleOrExplicitHidetag` |
| `.warn` | `commands/manual_warn*.go`: notice 1–2 dan `InteractiveMessage` 3/3 menandai satu target yang sama. `.warnlist` menandai anggota terverifikasi pada halaman itu melalui JID utama roster, termasuk bila nama kosong. Baris tak terverifikasi memakai indeks aman. Feedback pengurangan dan reset tetap pasif. Maksimum 3, Kick/Maafkan/Batal dari prompt yang sama, 5 menit, admin asal. | `TestManualWarnOfferMentionsTarget`, `TestManualWarnFeedbackLabels`, `TestManualWarnListIdentityTimeline`, `TestManualWarnForeignAndStale` |
| AFK set/return | `commands/group_cmds.go`, `app/afk_mentions.go`, `groups/group_features.go`: alamat asli pengirim grup, bukan PN pasangannya. Tanpa transport mention, nama aman atau teks biasa. Penyimpanan dan penghitung AFK bukan renderer. | `TestAFKSet*`, `TestSendAFKBack*` |
| `.tagall`, `.h` | `commands/group_cmds.go`: daftar bernomor tetap terlihat; hidetag memilih argumen sendiri, lalu teks/caption kutipan. Tolak ID tombol, isi privat atau kosong; hint tanpa kirim kosong. | `TestTagAll*`, `TestHidetag*` |
| Blacklist | `commands/group_blacklist_cmds.go`: hanya anggota yang berubah ditandai, bukan yang dikecualikan. | `TestBlacklistLIDTargetAndSkippedLIDNote`, `TestBlacklistExclusions` |
| AI grup, top chat, leaderboard dan profil | `ai/tools/{group_context_tools,profile_photo}.go` memformat handle. `commands/ai_cmds.go` → `app/ai_mentions.go` memeriksa roster grup, memilih primary, menjaga urutan dan batas, tidak mengulang kiriman gagal. Baris kutipan `>` dan kode bukan instruksi tag. `ai/composer/blocks.go:tagLine` hanya konteks model, bukan proto WA. | `TestAIMentionReply*`, `TestAILeaderboardReplyMentionsRankedMembers`, `TestProfilePhotoMentionCapCountsRawEntries` |
| Welcome/leave | `app/welcomer.go`: teks, caption gambar dan teks luar link preview bisa membawa mention; kartu order/product memakai nama atau label tanpa `@`. Foto tetap dari peserta pertama. | `TestImageNoticeFlowsFromStoredTypeToSend`, `TestWelcomeImageCaptionKeepsNativeMention` |
| Broadcast | `commands/broadcast_cmds.go`: salinan dan preview pasif; hanya footer PN owner eksplisit pada teks/caption yang terlihat dapat menandai. Audio/stiker tanpa caption tidak menyembunyikan target. | `TestBroadcast*` di `commands/broadcast_mention_test.go` |
| Status dan balasan status | `commands/group_status_cmds.go` dan preview SWGC pasif. `wa/ingest` tetap membaca asal status untuk `app/ai_turn_context.go` dan `commands/ai_cmds.go`; jangan teruskan `RemoteJID` sumber ke quote baru. | `TestGroupStatus*`, `TestNormalizeStatusReplyKeepsRemoteJID`, `TestAIStatusReply*` |
| Anti-delete dan QC/iQC | `app/antidelete.go` membersihkan salinan yang boleh disimpan; `commands/ios_quote.go` membuat teks gambar, bukan ping. | `TestAntideleteCloneNeutralizesMentions`, `TestQuoteInputNeutralizes*` |
| Profil, invite, info grup dan daftar owner | `commands/{ui_text,group_cmds,owner_cmds,operator_extra_cmds}.go`: nomor pada kolom data bukan tag. PN dapat dimasking sesuai kolom; LID tidak dicetak sebagai nomor. | `TestInfoGCHidesRawLID`, `TestOwnerListHidesRawLID`, tes mask dan invite |
| Menu dan carousel | `commands/{menu_cmds,search_carousel}.go` sudah memakai `wa.QuoteContextInfo` untuk kutipan asli. `wa/interactive/fakequote.go` membuat dekorasi sintetis, bukan bukti identitas. | `TestMenuRealQuoteNotFabricated`, `TestMenuFakeQuoteVariants` |

## Verifikasi

Cari jalur baru dengan `git grep -n -E 'MentionedJID|SendMentions\(|QuoteContextInfo\(|QuotedMessage:' -- 'internal/*.go' ':!*_test.go'`.
Periksa **teks dan metadata** serta input yang tidak termutasi, termasuk dua
namespace, suffix perangkat, kutipan bersarang, dan kegagalan roster/send.

```sh
go test -p 4 -parallel 4 -count=1 -shuffle=off -run '^Test(ManualWarnOfferMentionsTarget|VideoEnhanceNormalizedGroupVideo|HidetagUsesQuotedText|AIDiagTimestampsRenderWIB|ReplyAndStickerQuoteDoNotRetagLID)$' ./internal/wa ./internal/commands
```

Referensi perilaku: V1 `e368ae3`, `helpers/utils.js:141,504,721`,
`helpers/Events/group.js:450-479,838`, `helpers/interactive.js:980-983`;
whatsmeow `f9f3b1a41006` (`types/jid.go`, `send.go`, [diskusi mention](https://github.com/tulir/whatsmeow/discussions/259)).
Tes protobuf tidak membuktikan rendering atau notifikasi. Sesudah rilis yang
diizinkan, cek di dua akun: reply teks dan stiker pada pesan yang menandai akun
lain tidak mewariskan ping; tag aktif, prompt 3/3, AFK, top chat, tagall dan
hidetag mencapai penerima yang tepat. Catat perangkat dan hasil aktual.
