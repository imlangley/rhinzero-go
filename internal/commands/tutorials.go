package commands

import (
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"strings"
)

// Handler syntax lives beside commands; consumers never infer arguments from
// a tool name. These examples never authorize execution.
func TutorialUsage(spec dispatch.RouteSpec) []string {
	if len(spec.Usage) > 0 || spec.Hidden {
		return spec.Usage
	}
	if u, ok := commandTutorials[spec.Name]; ok {
		result := make([]string, len(u))
		for i, s := range u {
			result[i] = "{c}" + s
		}
		return result
	}
	return nil
}

var commandTutorials = func() map[string][]string {
	m := map[string][]string{
		"menu": {"menu", "menu <kategori>", "menu help <perintah>"}, "allmenu": {"allmenu"}, "set": {"set"}, "setthumb": {"setthumb (lampirkan media menu)"},
		"rhin": {"rhin <pesan>", "rhin <pertanyaan> (balas gambar/audio/PDF)"}, "resetaichat": {"resetaichat", "resetaichat current"}, "txt2img": {"txt2img <deskripsi gambar>"}, "imageedit": {"imageedit <instruksi> (balas gambar)"}, "aipreset": {"aipreset", "aipreset naruto (balas gambar)"}, "aiedit": {"aiedit", "aiedit ironman (balas gambar)"},
		"ytdlp": {"ytdlp <tautan>"}, "ytmp4": {"ytmp4 <tautan YouTube>"}, "ytmp3": {"ytmp3 <tautan YouTube>"}, "ytm4a": {"ytm4a <tautan YouTube>"}, "playvn": {"playvn <tautan YouTube>"}, "tiktok": {"tiktok <tautan TikTok>"}, "facebookdl": {"facebookdl <tautan Facebook>"}, "instagramdl": {"instagramdl <tautan Instagram>"}, "pinterestdl": {"pinterestdl <tautan Pinterest>"}, "threadsdl": {"threadsdl <tautan Threads>"}, "mediafire": {"mediafire <tautan>"}, "spotify": {"spotify <tautan lagu Spotify>"}, "gitclone": {"gitclone <tautan repositori GitHub>"}, "ytdl": {"ytdl <tautan YouTube> [mp3|m4a|mp4|vn]"}, "ytdlpstatus": {"ytdlpstatus"},
		"group": {"group linkgc", "group open", "group close"}, "setppgc": {"setppgc (balas gambar)"}, "setname": {"setname <nama grup>"}, "setdesc": {"setdesc <deskripsi grup>"}, "kick": {"kick @anggota", "add <nomor>"}, "promote": {"promote @anggota", "demote @anggota"}, "on": {"on <fitur>", "off <fitur>"}, "antilink": {"antilink on", "antilink list"}, "antibot": {"antibot on", "antibot off"}, "antitoxic": {"antitoxic on", "antitoxic add <kata>", "antitoxic list"}, "bancmd": {"bancmd <perintah>"}, "unbancmd": {"unbancmd <perintah>"}, "setwelcome": {"setwelcome <jenis> [teks]", "setleave <jenis> [teks]"}, "closetime": {"closetime 1 jam"}, "schedule": {"schedule list", "schedule add <pesan>|<buka|tutup>|22:00,Asia/Jakarta"}, "afk": {"afk [alasan]"}, "warn": {"warn @anggota [alasan]"}, "unwarn": {"unwarn @anggota"}, "resetwarn": {"resetwarn @anggota"}, "getpp": {"getpp @anggota"}, "inviteinfo": {"inviteinfo <tautan undangan>"}, "upswgc": {"upswgc <teks> (opsional: balas media)"},
		"game": {"game", "game <nama>"}, "kuis": {"kuis", "kuis <jenis>"}, "jawab": {"jawab <jawaban>"}, "s": {"s (lampirkan atau balas media)", "s <teks bawah>", "s |<teks atas>", "s <teks atas>|<teks bawah>"}, "soundsticker": {"soundsticker (balas video bersuara, maksimal 10 detik)"}, "burik": {"burik (balas gambar, video, atau audio)"}, "smeme": {"smeme <teks bawah> (balas gambar)", "smeme <teks atas>|<teks bawah> (balas gambar)"}, "qc": {"qc <teks>"}, "iqc": {"iqc <teks>"}, "swm": {"swm <nama>|<pembuat> (balas stiker)"},
		"remind": {"remind 1m tes", "remind list"}, "checklist": {"checklist add Belanja|beras, telur", "checklist list"}, "memory": {"memory", "memory forget-results"}, "textdoc": {"textdoc <teks>"}, "docinfo": {"docinfo (balas dokumen)"}, "pdftext": {"pdftext 1-5 (balas PDF)"}, "docask": {"docask <pertanyaan> (balas PDF)"},
		"setrespon": {"setrespon <pemicu> (balas pesan)"}, "delrespon": {"delrespon <pemicu>"}, "setcmd": {"setcmd <perintah> (balas media)"}, "delcmd": {"delcmd (balas media)"}, "setdata": {"setdata audio <welcome|leave> (balas audio)"}, "getdata": {"getdata audio <welcome|leave>"}, "deldata": {"deldata audio <welcome|leave> <nomor|all>"}, "broadcast": {"broadcast <teks>"}, "getcmd": {"getcmd <perintah>"}, "setpp": {"setpp (balas gambar)"}, "setabout": {"setabout", "setabout <teks> | <durasi>"}, "tagbot": {"tagbot", "tagbot <teks> | <durasi>", "tagbot semua on"}, "offline": {"offline [alasan]"}, "addlinkgc": {"addlinkgc <tautan undangan>"}, "masuk": {"masuk <tautan undangan>"}, "getchid": {"getchid <tautan kanal>"}, "hextorgba": {"hextorgba #ff5733"},
		"voice": {"voice", "voice <nama> <teks>"}, "elevenlabs": {"elevenlabs <nama>|<teks>"}, "setplan": {"setplan @pengguna <paket>"}, "addcredit": {"addcredit @pengguna <jumlah>"}, "setaffinity": {"setaffinity @pengguna <tingkat>"}, "resetcredit": {"resetcredit @pengguna"}, "banned": {"banned @pengguna <durasi>"}, "unbanned": {"unbanned @pengguna"}, "pack": {"pack", "pack send <nomor>"}, "packmeta": {"packmeta name <nama>", "packmeta publisher <pembuat>"}, "badword": {"badword list", "badword add|kata", "badword delete|kata"}, "blacklist": {"blacklist @anggota"}, "unblacklist": {"unblacklist @anggota"}, "colong": {"colong (balas pesan)"},
		"pin": {"pin <kata kunci>"}, "gis": {"gis <kata kunci>"}, "pinvid": {"pinvid <kata kunci>"}, "animesearch": {"animesearch (balas gambar anime)"}, "openimg": {"openimg <kata kunci>"}, "pixiv": {"pixiv <kata kunci>"}, "yande": {"yande <kata kunci>"}, "konachan": {"konachan <kata kunci>"}, "bing": {"bing <kata kunci>"}, "wikimedia": {"wikimedia <kata kunci>"}, "wallpaper": {"wallpaper <kata kunci>"}, "carigambar": {"carigambar <kata kunci>", "carigambar <kata kunci> -<sumber>"}, "terjemahkan": {"terjemahkan en <teks>"}, "deteksi": {"deteksi <teks>"}, "canvas": {"canvas", "canvas <gaya> [teks]"}, "baby": {"baby <boy|girl|random> (lampirkan gambar dan balas gambar berbeda)"}, "igqc": {"igqc <teks>"}, "ttqc": {"ttqc <teks>"}, "subtitleyt": {"subtitleyt <tautan YouTube>"}, "ssweb": {"ssweb <tautan>"}, "lyrics": {"lyrics <judul lagu>"},
	}
	for _, n := range strings.Fields("toimage tomp4 webp2jpg tomp3 removebg objectdetection img2prompt ocr deskripsikan colorize unblur clay zombie kompresvideo remini pinkgreen triggered getviewonce") {
		if m[n] == nil {
			m[n] = []string{n + " (balas media)"}
		}
	}
	for _, n := range strings.Fields("whatmusic transcribe") {
		m[n] = []string{n + " (balas audio)"}
	}
	for _, n := range strings.Fields("brat bratv ngl") {
		m[n] = []string{n + " <teks>"}
	}
	for _, n := range strings.Fields("textpro photooxy ephoto360") {
		m[n] = []string{n + " <tautan tema> <teks>"}
	}
	for _, n := range strings.Fields("tourl catbox tmpfile") {
		m[n] = []string{n + " (balas media)"}
	}
	for _, n := range strings.Fields("aidiag owner about profile pricing affinity listrespon listgc infogc leave getppgc warnlist cekapikey update reloadevents statistic online listlinkgc reaction affinitylist gempa batalkuis waifu neko") {
		m[n] = []string{n}
	}
	for _, n := range strings.Fields("addowner delowner") {
		m[n] = []string{n + " @pengguna"}
	}
	for _, n := range strings.Fields("pinstik safebooru danbooru") {
		m[n] = []string{n + " <kata kunci>"}
	}
	for _, n := range strings.Fields("remini enhance removebg objectdetection img2prompt ocr deskripsikan colorize unblur clay zombie pinkgreen") {
		m[n] = []string{n + " (balas gambar)"}
	}
	for _, n := range strings.Fields("vhd kompresvideo") {
		m[n] = []string{n + " (balas video)"}
	}
	m["d"] = []string{"d (balas pesan yang boleh dihapus)"}
	m["editfilter"] = []string{"editfilter <kode filter> (balas gambar)"}
	m["listuser"] = []string{"listuser", "listuser banned"}
	m["rch"] = []string{"rch <tautan kiriman kanal> <emoji>"}
	m["mlbb"] = []string{"mlbb", "mlbb build layla"}
	m["kataloggame"] = []string{"kataloggame", "kataloggame pokemon pikachu"}
	m["gtts"] = []string{"gtts id|halo"}
	return m
}()
