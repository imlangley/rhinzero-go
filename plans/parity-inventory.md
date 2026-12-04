# rhinzero-go v2 — Parity Inventory (M0.5, verified 2026-11-11)
> Orchestrator spot-check: 7/7 baris command acak cocok dengan sumber v1 (cmd + alias + file:line).
> Sumber: C:\Users\Rhin\Documents\GitHub\rhinzero @ 2026-11-11 — status per blueprint §1.1 — 138 registrasi ev.on (137 command + 1 log-line di owner.js:2352).

## Ringkasan
| Domain | ev.on | Status proposal |
| --- | ---: | --- |
| owner.js | 33 | 1 PARITY (.set), sisanya DEFERRED M7 (owner-only ops) |
| group.js | 19 | 9 MOCKED_UP (M6 core), 10 DEFERRED M7 |
| tools.js | 20 | 1 MOCKED_UP-opsional, 16 DEFERRED M7, 1 REJECTED, 2 PARITY (restored 2026-12-02) |
| downloader.js | 14 | 8 MOCKED_UP (M5), 6 DEFERRED M7 |
| search.js | 15 | DEFERRED M7 (lirik tetap M7; gis opsional M4.3b) |
| maker.js | 13 | 1 PARITY (.s sticker), 6 MOCKED_UP M4, 6 DEFERRED M7 |
| ai.js | 6 | MOCKED_UP M3 (semua core AI) |
| converter.js | 5 | DEFERRED M7 |
| others.js | 5 | 1 PARITY (.menu), 3 MOCKED_UP, 1 DEFERRED |
| affinity.js | 8 | 2 MOCKED_UP (M2.4), 6 DEFERRED (owner-only) |
| profile.js | 1 | PARITY (STATUS card, 9 alias) |
| about/pack/games/personal/tts/am | 1/1/1/2/3/0 | PARITY (.help) / DEFERRED M7 sisanya |

Total: 138 -> PARITY 4, MOCKED_UP ~30, DEFERRED ~100, REJECTED 3. Core go-live (E) menutup ~35 item.

---

## A. Command Inventory
Status: P=PARITY, M=MOCKED_UP, D=DEFERRED, R=REJECTED. Milestone = target; M7 = on-demand.

### ai.js - Milestone M3
| command | aliases | file:line | behavior | st | M | notes |
| --- | --- | --- | --- | --- | --- | --- |
| rhin | autoai, aichat, ai_interactive | ai.js:121 | AI chat PEL loop + persona + tool routing + credit guard | M | M3 | inti bot; device QA M8.1 |
| txt2img | text2img, stablediffusion, sdimg2img | ai.js:56 | Generate gambar dari teks (SD txt2img/i2i) | M | M3.7 | i2i alias dinamis |
| imageedit | edit, i2i alias dinamis | ai.js:353 | Edit gambar via model image-edit (reply gambar + prompt) | M | M3.7 | IMAGE_EDIT_* env |
| aipreset | + keys(aifilters) | ai.js:422 | Preset gaya gambar (naruto, luffy, disney, ghibli) | M | M3.7 | alias dinamis |
| aiedit | + keys(edits) | ai.js:494 | Edit gaya/warna (hitamkan, chibi, ironman, jadifigur) | M | M3.7 | alias dinamis |
| resetaichat | clearsesichat | ai.js:260 | Reset sesi AI chat per chat/user | M | M3.6 | - |

### maker.js - Milestone M4
| command | aliases | file:line | behavior | st | M | notes |
| --- | --- | --- | --- | --- | --- | --- |
| s | sticker, setiker, stiker, stc, stkr | maker.js:318 | Buat sticker WebP+EXIF (image/video max 10s) | P | M4.1 | device-verified wajib 1.1 |
| swm | stickerwm, setikerwm, colongstiker/stc/sticker | maker.js:439 | Sticker dengan watermark packname/author teks | M | M4.1 | port exif.js |
| smeme | stickermeme, stikermeme | maker.js:526 | Sticker meme: teks atas/bawah gambar | M | M4.3 | - |
| qc | quoted | maker.js:578 | Bubble chat bergaya WA dengan avatar+teks | M | M4.3 | - |
| brat | brathd, bart, bratgenerator | maker.js:707 | Teks brat-style (HD varians) | M | M4.3 | - |
| bratv | bratvid, bratvidhd, bartvideo(+3) | maker.js:821 | Brat versi video animasi | D | M7 | - |
| iqc | iqc-wa | maker.js:746 | Quote-image ke sticker bergaya WA | D | M7 | - |
| ngl | fake-ngl | maker.js:788 | Gambar fake NGL anonymous message | D | M7 | - |
| emojimix | - | maker.js:870 | Gabung 2 emoji jadi 1 gambar | D | M7 | - |
| pinkgreen | - | maker.js:903 | Efek pink/green pada gambar | D | M7 | - |
| burik | burikan, blur | maker.js:953-1047 | Degradasi JPEG/video/MP3 tetap; blur terpisah | M | M4.3 | Profil FFmpeg diuji Windows/Linux; improved: hapus legacy reply15s, semua audio safety16MiB/600s; real16s reply MP3 lulus. Bounds/deviation di PROGRESS; device belum dicek. |
| triggered | triggered-image, triggered-video | maker.js:1021 | Efek triggered GIF/video | M | M4.3 | ffmpeg |

### downloader.js - Milestone M5
| command | aliases | file:line | behavior | st | M | notes |
| --- | --- | --- | --- | --- | --- | --- |
| ytdlp | yt-dlp, dl, download, unduh, yt, youtube, ig, fb, x, xdl, twdl, twitdl, vimeo, vm, dailymotion, dm, twitch, tw, reddit, rd, soundcloud, sc, bandcamp, mixcloud, mc, ytmusic, ytm | downloader.js:451 | Queue yt-dlp/generic per-platform; audio-first utk sc/bc/mc/ytm | M | M5.1 | inti downloader; Go: vimeo/dm/twitch dihapus 2026-12-04 (URL ditolak sebelum subprocess; alias dicabut di lane engine) |
| ytmp3 | ytm4a, play, ytmp4, playvn | downloader.js:927 | YouTube ke mp3/m4a (doc) / mp4 / VN | M | M5.1 | badword guard |
| tiktok | tiktokdl, tt, ttdl, tikdl, ttdown | downloader.js:752 | TikTok/douyin video (wm/no-wm) | M | M5.1 | via yt-dlp |
| facebookdl | fbdl, facebook | downloader.js:1103 | FB video via yt-dlp | M | M5.1 | - |
| instagramdl | igdl, instagram | downloader.js:1153 | IG post/reels via yt-dlp | M | M5.1 | - |
| pinterestdl | pindl, pinsearch | downloader.js:655 | Pinterest media via gallery-dl | M | M5.2 | - |
| ytdlpstatus | ytdlpcek | downloader.js:631 | Cek status biner yt-dlp (owner) | D | M7 | - |
| mediafire | mediafiredl | downloader.js:702 | Direct-file mediafire scraper | D | M7 | toolkit/downloaders/mediafire.js |
| spotify | spotdl, spodl, spdl | downloader.js:852 | Spotify track ke audio | D | M7 | - |
| gitclone | - | downloader.js:1205 | Clone repo GitHub ke zip/doc | D | M7 | - |
| ytdl | youtubedl, youtubedownloader | downloader.js:1249 | YouTube legacy (video/audio arg) | D | M7 | overlap ytmp3; REJECTED kandidat |

### group.js - Milestone M6
| command | aliases | file:line | behavior | st | M | notes |
| --- | --- | --- | --- | --- | --- | --- |
| group | resetlink, open, close, linkgc, setppgc | group.js:31 | Sub-menu grup: reset/open/close link, set foto grup | M | M6.1 | - |
| kick | add | group.js:231 | Kick/tambah member (admin+botAdmin) | M | M6.1 | - |
| promote | demote | group.js:1212 | Promote/demote admin | M | M6.1 | - |
| on | off | group.js:484 | Toggle fitur grup (welcome, antilink, dsb) | M | M6.1 | - |
| antilink | - | group.js:607 | Anti-link on/off/kick-mode | M | M6.1 | - |
| antibot | - | group.js:654 | Anti-bot detector on/off | M | M6.1 | - |
| antitoxic | - | group.js:685 | Filter kata toxic on/off | M | M6.1 | badwords.json |
| bancmd | - | group.js:732 | Blokir command di grup | M | M6.1 | - |
| unbancmd | - | group.js:770 | Buka blokir command | M | M6.1 | - |
| setwelcome | setleave | group.js:1330 | Template welcome/leave (type+text) | M | M6.1 | - |
| tagall | hidetag, h | group.js:448 | Mention semua / hidetag (admin); guard antitagall | D | M7 | h sengaja tak masuk listmenu |
| blacklist | unblacklist | group.js:264 | Blacklist user di grup | D | M7 | - |
| getpp | - | group.js:309 | Foto profil user (mention) | D | M7 | - |
| getppgc | - | group.js:330 | Foto profil grup | D | M7 | - |
| infogc | infogroup | group.js:351 | Info grup + preferences | D | M7 | murah; naikkan bila perlu |
| afk | - | group.js:816 | Set status AFK + alasan (max 100 char, tanpa link) | D | M7 | - |
| schedule | schedules | group.js:916 | Jadwal open/close grup (cron-like) | D | M7 | jobs/scheduler |
| inviteinfo | - | group.js:1127 | Info grup dari link invite | D | M7 | - |
| opentime | closetime | group.js:1244 | Buka/tutup grup terjadwal | D | M7 | - |
| upswgc | swgroup, swgc | group.js:1404 | Kirim SW dari grup (admin) | D | M7 | - |

### tools.js - M7 default
| command | aliases | file:line | behavior | st | M | notes |
| --- | --- | --- | --- | --- | --- | --- |
| tourl | termaicdn, upload, cdn | tools.js:303 | Upload media ke CDN (termai/R2) kirim link | M | M4.4 | dipakai lintas fitur; naik ke M4.4 |
| catbox | - | tools.js:280 | Upload ke catbox.moe | D | M7 | uploaders |
| tmpfile | tmpfiles | tools.js:256 | Upload ke tmpfiles.org | D | M7 | uploaders |
| remini | hd | tools.js:218 | Enhance foto (AI image edit) | D | M4b/M7 | services/media/rhinImageEdit |
| enhance | upscale | tools.js:359 | Upscale gambar | D | M4b/M7 | idem |
| vhd | videoenhance, videohd, enhancevideo | tools.js:446 | Enhance video | D | M4b/M7 | services/media/videoEnhancer |
| audio2text | audio2txt, transcribe | tools.js:582 | Transkripsi audio | D | M4b/M7 | services/media/transcribe |
| whatmusic | musixsearch, searchmusic, searchsong, musicrecognition | tools.js:554 | Kenali lagu dari audio | D | M4b/M7 | services/media/musixsearch |
| docinfo | fileinfo | tools.js:120 | Metadata dokumen | D | M7 | - |
| pdftext | readpdf | tools.js:137 | Ekstrak teks PDF | D | M7 | services/document/pdfTools |
| docask | askpdf | tools.js:161 | Tanya-jawab isi PDF (AI) | D | M7 | - |
| img2prompt | tomprompt, imgtoprompt, imagetoprompt, image2prompt | tools.js:327 | Deskripsi gambar jadi prompt (vision) | D | M7 | vision sudah core; command ini ekor |
| ss | ssweb | tools.js:516 | Screenshot URL | D | M7 | butuh headless browser |
| getchid | getchannelid, getsaluranid, getidsaluran | tools.js:601 | ID channel dari link channel | D | M7 | - |
| colongplay | cp | tools.js:683 | Tampilkan ulang payload .colong sekali pakai | P | - | restored 2026-12-02: RAM relay, sender-bound, 6-digit, 10m, cap 20 |
| colong | c | tools.js:704 | Salin payload proto pesan yang di-reply ke DM | P | - | restored 2026-12-02: sumber env.Quoted.RawQuoted (Go tak punya message store) |
| removebg | rbg, rmbg | tools.js:760 | Hapus background gambar | D | M7 | API eksternal |
| objectdetection | - | tools.js:794 | Deteksi objek gambar | D | M7 | - |
| hextorgba | rgbatohex, change | tools.js:845 | Konversi warna hex ke rgba | R | - | utilitas trivia, tidak dipakai |
| rch | - | tools.js:870 | React ke pesan channel WA | D | M7 | - |

### search.js - M7 default; gis opsi M4.3b
| command | aliases | file:line | behavior | st | M | notes |
| --- | --- | --- | --- | --- | --- | --- |
| pin | pinterest, pinterestsearch | search.js:410 | Cari gambar Pinterest | D | M7 | providers/pinterest |
| pinstik | pinstick, pinstiker, pinsticker | search.js:468 | Cari sticker Pinterest | D | M7 | - |
| gis | image, gimage, googleimage, gimg, googleimg | search.js:511 | Google image search | D | M4.3b/M7 | opsional naik M4.3b |
| pinvid | pinterestvid, pinterestvideo | search.js:584 | Cari video Pinterest | D | M7 | - |
| animesearch | - | search.js:725 | Trace anime dari gambar | D | M7 | services/ai/animeTools |
| liriksearch | lyrics, lirik | search.js:792 | Cari lirik lagu | D | M7 | services/lyrics; juga tool AI |
| safebooru | booru | search.js:876 | Booru SFW search | D | M7 | - |
| danbooru | - | search.js:945 | Danbooru search | D | M7 | - |
| waifu | waifuim | search.js:1034 | Random waifu image | D | M7 | badword gate |
| neko | nekos | search.js:1103 | Random neko image | D | M7 | badword gate |
| openimg | openverse | search.js:1154 | Openverse CC image search | D | M7 | - |
| pixiv | pixiv_safe | search.js:1222 | Pixiv search (safe) | D | M7 | PIXIV_REFRESH_TOKEN |
| pixiv_nsfw | - | search.js:1293 | Pixiv search (NSFW) | D | M7 | gate badword/owner |

### converter.js - M7
| command | aliases | file:line | behavior | st | M | notes |
| --- | --- | --- | --- | --- | --- | --- |
| toimage | toimg | converter.js:76 | Sticker ke image | D | M7 | ffmpeg |
| tomp4 | tovideo, togif, mp4 | converter.js:103 | Sticker/gif ke video | D | M7 | - |
| webp2jpg | webptojpg, webp2png, webptopng | converter.js:164 | WebP ke jpg/png | D | M7 | - |
| tomp3 | toaudio, tovn, mp3 | converter.js:195 | Video/audio ke mp3/vn | D | M7 | - |
| textdoc | todoc | converter.js:240 | Teks ke dokumen | D | M7 | - |

### owner.js - M7; .set core
| command | aliases | file:line | behavior | st | M | notes |
| --- | --- | --- | --- | --- | --- | --- |
| set | - | owner.js:80 | Carousel .set: on/off config runtime (ephemeral per-scope, public, partResponse, dll) + persist config.json | P | M2.5 | device-verified wajib 1.1 |
| setthumb | setvideo (array setmedia) | owner.js:1228 | Set thumbnail/video menu (owner) | D | M7 | - |
| setpp | - | owner.js:1252 | Set foto profil bot | D | M7 | - |
| badword | - | owner.js:1271 | Kelola daftar kata toxic global | D | M7 | - |
| getdata | - | owner.js:1311 | Inspect store key (owner) | D | M7 | - |
| deldata | - | owner.js:1342 | Hapus store key | D | M7 | - |
| setdata | - | owner.js:1393 | Tulis store key | D | M7 | - |
| banned | unbanned | owner.js:1473 | Ban/unban user global | D | M7 | - |
| cekapikey | - | owner.js:1528 | Cek validitas API key xterm | D | M7 | - |
| backup | - | owner.js:1565 | Backup DB/config, kirim file | D | M7 | - |
| csesi | clearsesi, clearsession, clearsessi | owner.js:1615 | Clear sesi WA | D | M7 | - |
| offline | online | owner.js:1639 | Mode offline/online bot | D | M7 | persona offline.md |
| addowner | delowner | owner.js:1669 | Kelola daftar owner | D | M7 | - |
| update | - | owner.js:1689 | Self-update proses | D | M7 | v2: systemd, kemungkinan REJECTED |
| upswownergc | - | owner.js:1710 | SW ke grup owner | D | M7 | - |
| addrespon | setresponse, setrespon, adresponse | owner.js:1814 | Auto-response trigger | D | M7 | - |
| delrespon | delresponse | owner.js:1831 | Hapus auto-response | D | M7 | - |
| listrespon | listresponse | owner.js:1867 | Daftar auto-response | D | M7 | - |
| setcmd | - | owner.js:1914 | Alias command kustom | D | M7 | - |
| delcmd | - | owner.js:1937 | Hapus alias kustom | D | M7 | - |
| addlinkgc | dellinkgc | owner.js:1968 | Daftar link grup tercatat | D | M7 | - |
| listlinkgc | - | owner.js:1994 | Lihat link grup | D | M7 | - |
| masuk | join | owner.js:2011 | Join grup via link | D | M7 | - |
| leave | keluar | owner.js:2035 | Keluar grup | D | M6.3 | pakai forgetChat quirks |
| listgc | listgroup | owner.js:2128 | Daftar grup aktif | D | M7 | - |
| reloadevents | - | owner.js:2168 | Hot-reload handler | R | - | v2: command table statis, tak relevan |
| listuser | - | owner.js:2181 | Daftar user | D | M7 | - |
| getcmd | getevents | owner.js:2316 | Dump definisi event (debug) | D | M7 | - |

### others.js / about.js / profile.js / affinity.js - M2
| command | aliases | file:line | behavior | st | M | notes |
| --- | --- | --- | --- | --- | --- | --- |
| menu | m, commands | others.js:120 | Menu interaktif per-tag + credit user | P | M2.5 | device wajib |
| ownercontact | ownercontacts, kontakowner, contactowner, owner | others.js:104 | Kartu kontak owner (vCard) | M | M2.5 | - |
| reaction | menureaction, reactionmenu | others.js:903 | Bantuan menu reaction | D | M7 | - |
| rvome | rvo, getviewonce | others.js:914 | Buka view-once media | D | M7 | - |
| d | del, delete | others.js:938 | Hapus pesan bot (quote) | M | M2.5 | - |
| statistic | stats | others.js:966 | CPU/mem/runtime stats | M | M1.4 | overlap health |
| help | guide, panduan, cara | about.js:20 | Panduan pakai bot | P | M2.5 | bagian .menu |
| STATUS card | profile, me, whoami, status, prof, limit, credit, saldo, credits | profile.js:74 | Kartu profil+credit+affinity; owner bisa lihat user lain | P | M2.4 | 1 ev.on, 9 alias |
| pricing | plans, paket, topup | affinity.js:83 | Quote order top-up paket | M | M2.4 | orderQuoteReplies |
| setplan | userplan | affinity.js:98 | Set plan user (owner) | D | M7 | - |
| addcredit | topupcredit | affinity.js:156 | Tambah credit (owner) | D | M7 | - |
| setaffinity | setaff | affinity.js:211 | Set tier affinity (owner) | D | M7 | - |
| affinity | aff, cekaffinity | affinity.js:237 | Lihat tier + bonus affinity | M | M2.4 | core 1.1 |
| affinitylist | afflist | affinity.js:268 | Daftar tier semua user (owner) | D | M7 | - |
| resetcredit | resetlimit, resetrate | affinity.js:289 | Reset credit/rate user (owner) | D | M7 | - |

### pack.js / games.js / personal.js / tts.js / am.js - M7
| command | aliases | file:line | behavior | st | M | notes |
| --- | --- | --- | --- | --- | --- | --- |
| pack | spack, stikerpack, stickerpack, packstiker, packsticker, paketstiker, paketsticker | pack.js:96 | Sticker pack list/buat pack (EXIF store) | D | M7 | db/stickers |
| game | games | games.js:20 | Rich-HTML game bubble (chess, 2048, mario, snake, tetris, tictactoe) | D | M7 | services/games + ui/richHtml |
| remind | reminder, ingatkan | personal.js:152 | Reminder personal | D | M7 | reminderDispatcher |
| checklist | todo | personal.js:161 | Checklist/todo personal | D | M7 | checklists |
| voice | tts, vn, + 18 nama voice | tts.js:55 | TTS multi-voice (prabowo, bella, jokowi, dll) | D | M7 | services/tts/gtts |
| elevenlabs | - | tts.js:85 | TTS ElevenLabs voice|text | D | M7 | - |
| gtts | - | tts.js:136 | TTS Google lang|text | D | M7 | - |
| am | alight, ampremium, amforge | services/am/amCommand.js:265 | Alight Motion premium: mint/finish preset via amforge | D | M7 | butuh AMFORGE_ROOT + CF worker |
| amadm | amadmin | services/am/amAdmin.js:465 | Admin AM (owner) | D | M7 | - |
| broadcast | bc | services/broadcast/broadcastCommand.js:37 | Broadcast ke semua chat (owner) | D | M7 | - |

---

## B. Services inventory
| service | file(s) | purpose 1-line | st | v2 M |
| --- | --- | --- | --- | --- |
| ai (inti) | services/ai/rhinService.js, chatClient.js, session.js, compaction.js, promptBuilder.js, promptComposer.js | Chat loop PEL: provider call, session, compaction (64k/256k), prompt compose | M | M3 |
| ai (tools) | aiToolRegistry.js, webTools.js, animeTools.js, lyricsTool.js | Registry + tool web/fetch/search + anime + lirik untuk PEL | M | M3.3 |
| ai (safety) | fetchSafety.js, aiCommandPolicy.js, aiCommandSanitize.js + guard auto-AI privat (config) | Filter izin tool/konteks/URL + guard auto-AI privat | M | M3.3 |
| ai (observ) | pelObservability.js, pelEvidence.js, pelRecovery.js, pelConfig.js, statsHelper.js, timeContext.js, toolCallDedupe.js | Evidence/honesty invariant, metrics, recovery loop | M | M3.5 |
| ai (vision) | imageVision.js | Ingest gambar jadi multimodal turn | M | M3.7 |
| ai (misc) | responseFormatting.js, whatsappTextContract.js, intentVocabulary*.js, conversationIntentVocabulary.js, rhinAI.js, aiRuntimeCommands.js | Format output WA + vocab intent | M | M3.4 |
| am | services/am/* (10 file: amCommand, amService, amForge, amStore, amLinkStore, amLoginWatcher, amInteractive, amAdmin, amRuntime, amEnv) | Alight Motion premium: preset mint/finish, magic-link CF KV, admin | D | M7 |
| broadcast | broadcastCommand/Interactive/Runtime/Service | Broadcast massal (owner) | D | M7 |
| document | document/pdfTools.js | Ekstrak/olah PDF | D | M7 |
| games | games/gameCatalog.js + games/html/* (6 game) | Katalog + HTML game interaktif | D | M7 |
| lyrics | lyrics.js | Lookup lirik via xterm API | D | M7 |
| media | media/rhinImageEdit.js, videoEnhancer.js, transcribe.js, musixsearch.js | Image-edit AI, enhance video, transkripsi, music recognition | D | M4b |
| personal | personal/reminders.js, reminderDispatcher.js, checklists.js, shared.js | Reminder + checklist personal | D | M7 (jobs/) |
| tts | tts/gtts.js | TTS engine (multi provider voice) | D | M7 |

---

## C. Toolkit support layers
| v1 path | purpose | v2 package | core? |
| --- | --- | --- | --- |
| toolkit/credit/{creditCore,featureCosts,targetResolver}.js | Saldo, biaya fitur, resolve target credit | internal/credits | CORE |
| toolkit/db/appDataStore.js + sqliteClient.js | App-data SQLite (profiles, credits, XP, prefs) | internal/store | CORE |
| toolkit/db/*.json (cmd, prefs, badwords, links, fquoted, response, setCmd, lids, audio) + groups/ + user/ + stickers/ | Legacy JSON fallback stores | internal/store (remodel SQL; dibuang per 2.1) | CORE (migrasi) |
| toolkit/downloaders/* (ytDlp, galleryDl, mediafire, resolverChain, proxyConfig, cookieRegistry, autoUpdater, updater, platforms, mediaFormats, apiMediaMaterialize, shared, types, vocab) | Queue + resolver + updater biner download | internal/download | CORE |
| toolkit/media/{exif,ffmpeg,ffmpegRuntime,localConvert,cache,stickerPackStore,stickerPool,mediaIntentVocabulary} | EXIF sticker, ladder ffmpeg, konversi lokal | internal/media | CORE |
| toolkit/providers/* (pinterest, googleimage, pixiv, danbooru, safebooru, waifu, neko, openverse, queryBoundary, imageIntentVocabulary) | Provider search gambar | internal/media/search | long-tail (M4.3b/M7) |
| toolkit/uploaders/{catbox,cdnTermai,tmpFiles} | Upload ke CDN publik | internal/media/upload | long-tail |
| toolkit/storage/r2.js | R2 object storage | internal/media/upload | long-tail |
| toolkit/observability/{panelLogger,commandTiming,sendContext} | Log terstruktur, timing, send context | internal/observability | CORE |
| toolkit/runtime/{preflight,mapSweeper} | Preflight startup + sweeper timer pusat | internal/health + internal/jobs | CORE |
| toolkit/set/{config.json,global.js,xtermApi.js,thumb.jpg,locale/} | Kontrak config + global Data + API xterm | internal/config | CORE |
| toolkit/ui/* (messageText, messageBuilders, listSections, nativeSelectList, richHtml, richMenu, richProof, commandFeedback, orderQuoteReplies) | Render pesan/menu/interaktif | internal/wa/interactive + internal/commands helpers | CORE |
| toolkit/ai/{actionMemory,userFacts,mediaOutputCommands} | Memori aksi, fakta user, output media AI | internal/ai | CORE |
| toolkit/web/urlIntentVocabulary.js | Vocab URL intent | internal/ai/tools | CORE (AI) |
| toolkit/func/* (format, jid, string, mediaUtils, backup, rhinEnv) | Util umum | internal/app + per-package utils | CORE |
| toolkit/utils/{lru,safeJson} | LRU + JSON aman | stdlib/internal | CORE |
| toolkit/archive/zipWriter.js | Zip untuk pack/backup | internal/media | long-tail |
| root: fetchGuards.js, detector.js, ownerIdentity.js, store.js, tempLifecycle.js, voiceCircuitBreaker.js, color.js, commandCapabilities.js, commandHelp.js, configLoader.js, func.js, usr.js | Guard fetch, detector media, identitas owner, in-memory WA store, temp lifecycle, circuit breaker voice | internal/{ai,config,wa,store,jobs,health} | CORE (sebagian) |

---

## D. Config & env map

### config.json (toolkit/set/config.json)
| key | v2 package |
| --- | --- |
| owner, botname, botfullname, botnickname, ownername, locale | internal/config |
| cfg.public, cfg.prefix, cfg.register, cfg.button, cfg.editmsg, cfg.similarCmd, cfg.gcurl, cfg.ownerContacts | internal/config + internal/dispatch |
| cfg.ai_interactive{group,private,partResponse} | internal/ai |
| cfg.autotyping, autoreadsw, autoreadpc, autoreadgc, linkpreview, welcome, reactsw, call, antitagowner, keyChecker, replyAi | internal/wa (behavior flags) |
| cfg.ephemeral, ephemeralGroup, ephemeralPrivate | internal/wa/ephemeral |
| cfg.menu{tags, chId, thumbnailUrl, ownerContacts*, video, activeType} | internal/commands/menu |
| cfg.ai_config{compaction_token_threshold, max_history_tokens, recent_messages_after_compact, session_timeout_min, max_tool_rounds, short_reply_pattern, error_msg_*} | internal/ai |
| cfg.private_auto_ai_guard | internal/ai (safety) |
| cfg.affinity_tiers (6 tier, xpReq/creditBonus/personality) | internal/credits |
| cfg.first.autoai{max,delay} | internal/ai |
| cfg.ai_voice | internal (tts, M7) |
| api.xterm{key,url} | internal/ai/provider |

### env (123 nama unik, .env.example)
| group | env | v2 package |
| --- | --- | --- |
| Runtime | NODE_ENV, PORT, WA_PHONE_NUMBER, BOT_OWNER_NUMBERS, RHIN_TEMP_ROOT, HOT_RELOAD_EVENTS, DETECTOR_FILE_WATCH | internal/config (hot-reload/detector: REJECTED v2) |
| AI models | RHIN_API_KEY, RHIN_API_BASE_URL, AI_MODEL, FAST_MODEL, FALLBACK_MODEL, VISION_MODEL, IMAGE_EDIT_MODEL, THINKING_EFFORT | internal/ai/provider |
| AI budget | AI_MAX_TOKENS, AI_MAX_TOOL_ROUNDS, AI_TURN_BUDGET_MS, AI_TOOL_RESULT_CHAR_BUDGET, AI_COMPACTION_MAX_TOKENS, AI_VISION_MAX_TOKENS, AI_CHAT_TIMEOUT_MS, AI_VISION_TIMEOUT_MS, AI_MAX_SESSIONS, AI_MAX_GROUP_SESSIONS, AI_PEL, PEL_MAX_SEARCH, PEL_MAX_FETCH, DEBUG_AI | internal/ai |
| Search/fetch | SEARCH_MODEL, SEARCH_FALLBACK_MODEL, PERSON_SEARCH_MODEL, WEB_FETCH_MODEL, SEARCH_MAX_RESULTS, SEARCH_CONTEXT_RESULTS, SEARCH_VARIANT_PARALLEL, WEB_FETCH_CONTEXT_CHAR_BUDGET, WEB_CRAWL_MODEL, WEB_CRAWL_LIMIT_MAX, WEB_CRAWL_DEPTH_MAX, WEB_CRAWL_BREADTH_MAX, WEB_CRAWL_CONTEXT_CHAR_BUDGET, WEB_FETCH_URLS_MAX, SEARCH_CONTEXT_CHAR_BUDGET | internal/ai/tools |
| Image edit | IMAGE_EDIT_SIZE, IMAGE_EDIT_QUALITY, IMAGE_EDIT_BACKGROUND, IMAGE_EDIT_DETAIL, IMAGE_EDIT_CODEC, IMAGE_EDIT_RESPONSE_FORMAT, IMAGE_EDIT_COMPRESSION | internal/ai/vision |
| API keys | XTERM_API_KEY, XTERM_API_URL, TERMAI_CDN_KEY, TENOR_API_KEY, PIXIV_REFRESH_TOKEN | internal/config + media/search |
| R2 | R2_ENABLED, R2_ACCOUNT_ID, R2_ACCESS_KEY_ID, R2_SECRET_ACCESS_KEY, R2_BUCKET, R2_PUBLIC_BASE_URL, R2_SIGNED_URL_TTL_SECONDS, R2_MAX_UPLOAD_MB, R2_BACKUP_ENABLED, R2_PUBLIC_STICKERS | internal/media/upload |
| Downloader | GALLERY_DL_BINARY, YTDLP_YOUTUBE_CLIENT, YTDLP_CONCURRENCY, YTDLP_MAX_QUEUE, YTDLP_MAX_MB (code), DOWNLOADER_PROXY, GROUP_STATS_FLUSH_MS | internal/download |
| AM | AMFORGE_ROOT, AM_FEATURE, AM_SOCIAL_IG/TT/YT, CLOUDFLARE_ACCOUNT_ID, CLOUDFLARE_API_TOKEN, AM_CF_ACCOUNT_ID, AM_CF_API_TOKEN, AM_KV_NAMESPACE_ID, AM_KV_KEY_PREFIX, AM_LINK_TIMEOUT_SEC, AM_LINK_POLL_SEC, AM_LINK_SKEW_MS, AM_LINK_HTTP_BASE, AM_LINK_HTTP_SECRET, AM_OPEN_BRIDGE_BASE, AM_PHOTO_URL | (M7, am) |
| Ops/debug | MEMORY_LOG_INTERVAL_MS, MEMORY_LOG_MIN_DELTA_MB, OWNER_RUNTIME_DANGEROUS_COMMANDS, RUNTIME_PREFLIGHT_STRICT, PANEL_REDACTION, PANEL_LOG_LEVEL, DEBUG_STACK | internal/observability + internal/health |
| WA crypto (zapo) | ZAPO_X25519_FORCE_JS, ZAPO_XEDDSA_FORCE_JS, ZAPO_NATIVE_BACKEND | REJECTED (tidak relevan di Go/whatsmeow) |
| WA session | ZAPO_SESSION_ID, ZAPO_MAX_RECONNECT, ZAPO_DEBUG, ZAPO_GROUP_META_TTL_MS, WA_MEDIA_FETCH_TIMEOUT_MS | internal/wa (session/connect) |
| WA presence | WA_MARK_ONLINE, WA_DEVICE_BROWSER, WA_DEVICE_OS_NAME, WA_DEVICE_OS_VERSION, WA_QR_PNG_PATH, WA_PAIRING_MODE, WA_PAIRING_RETRY_MS, WA_PAIRING_RETRY_MAX, WA_PAIRING_CODE | internal/wa (pair/presence) |
| WA store | WA_MESSAGE_STORE_FILE, WA_MESSAGE_STORE_MAX_PER_CHAT, WA_MESSAGE_STORE_MAX_CHATS, WA_MESSAGE_STORE_CHAT_TTL_MS, WA_MESSAGE_STORE_WRITE_DEBOUNCE_MS, WA_QUOTE_FETCH_ENABLED, WA_QUOTE_FETCH_TIMEOUT_MS, WA_QUOTE_FETCH_COUNT | internal/store (whatsmeow store; quote-fetch opsional) |
| Log redaction | PANEL_REDACTION, PANEL_LOG_LEVEL, DEBUG_STACK, ZAPO_DEBUG | observability (diulang utk keterbacaan) |

---

## E. Proposed core go-live definition (gate M8.1)
Deferred 100% by default; daftar ini yang mengunci minimal set:

**Interaktif & navigasi (wajib PARITY, device-verified):**
- .menu / .m / .commands - others.js:120
- .set carousel - owner.js:80
- .about / .help - about.js:20
- .am command shell - amCommand.js:265 (M7 default, naik ke core bila user override)

**AI chat (MOCKED_UP, device QA di M8.1):**
- .rhin / .aichat + resetaichat - ai.js:121, ai.js:260
- PEL tool loop + web tools + evidence/honesty - services/ai/* (bagian B)
- Vision turn + image edit - ai.js:353/422/494 + imageVision.js

**Sticker (wajib PARITY device):**
- .s + EXIF packname/author - maker.js:318 + toolkit/media/exif.js
- ffmpeg ladder konversi - toolkit/media/ffmpeg.js

**Downloader (MOCKED_UP, device M8.1):**
- .ytdlp umbrella + .ytmp3/.play/.ytmp4 - downloader.js:451/927
- .tiktok/.facebookdl/.instagramdl/.pinterestdl - downloader.js:752/1103/1153/655
- yt-dlp + gallery-dl queue + proxy + auto-update - toolkit/downloaders

**Group/admin/ephemeral (MOCKED_UP, device M8.1):**
- group.js:31/231/1212/484/607/654/685/732/770/1330
- ephemeral policy quirks (M6.2 a-f) + forgetChat (M6.3)

**Credits & affinity:**
- STATUS card (.profile/.limit/.credit) - profile.js:74
- .pricing/.affinity - affinity.js:83/237
- credit core + feature costs + rate limit (WIB window + reserve-commit) - toolkit/credit/* jadi internal/credits
- affinity tier + XP - internal/credits

**Owner ops minimum:**
- owner JID guard + BOT_OWNER_NUMBERS - ownerIdentity.js jadi internal/dispatch guards
- .d/.del delete self echo

**Health & observability:**
- /health /livez /readyz kontrak v1 - M1.4
- panelLogger JSON + command timing - M1.3

**Config invarian:**
- config.json recovery + hot-config .set persist - M1.2
- artifact tanpa live config.json - M8.2

**Persona:**
- persona/* 7 file verbatim (M1.1b) - offline.md runtime placeholder dipertahankan

**Di luar core (default DEFERRED M7):**
- converter, tools (pdf/remini/enhance/transcribe/whatmusic/ss/removebg/objectdetection), search providers (booru/pixiv/waifu/neko/pinterest/gis), pack, profile-extra, broadcast, games, tts, lyrics, personal (reminder/checklist), am premium, document
- owner-only ops (backup/update/listgc/listuser/dll) - ekor M7
- REJECTED v2: hextorgba, reloadevents, ZAPO_* env, HOT_RELOAD_EVENTS/DETECTOR_FILE_WATCH, update (self-update via git; v2 pakai systemd saja)
- RESTORED 2026-12-02: colongplay/colong (RAM relay dari Quoted.RawQuoted; `.colongplay` Hidden dari katalog seperti `listmenu:false` v1)

---

**Validation note:** 138 registrasi ev.on dihitung dari grep ev.on( di seluruh helpers/Events/ (owner.js:2352 = log-line, bukan command). Orchestrator dapat spot-check 10 baris acak dari tabel A - file:line merujuk commit v1 aktif 2026-11-11.
