package commands

import "strings"

// choiceLabel is the readable name and purpose of one fixed option. The typed
// token stays the command argument; people only see the name and the purpose.
type choiceLabel struct{ title, purpose string }

// mediaKindTitle names a stored media kind for people.
func mediaKindTitle(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "image":
		return "Gambar"
	case "video":
		return "Video"
	case "audio":
		return "Audio"
	case "sticker":
		return "Stiker"
	case "document":
		return "Dokumen"
	case "text":
		return "Teks"
	}
	return resultCardLabel(kind)
}

var quizTypeLabels = map[string]choiceLabel{
	"family100":         {"Family 100", "Tebak jawaban survei terbanyak"},
	"tebakgambar":       {"Tebak Gambar", "Tebak kata dari petunjuk gambar"},
	"tebaklontong":      {"Tebak Lontong", "Teka-teki dengan jawaban nyeleneh"},
	"tebakbendera":      {"Tebak Bendera", "Tebak negara dari benderanya"},
	"asahotak":          {"Asah Otak", "Pertanyaan singkat untuk melatih logika"},
	"tebakkata":         {"Tebak Kata", "Tebak kata dari petunjuk"},
	"tebakkalimat":      {"Tebak Kalimat", "Tebak kalimat dari petunjuk"},
	"tebakkimia":        {"Tebak Kimia", "Tebak unsur dan lambang kimia"},
	"tebaklogo":         {"Tebak Logo", "Tebak merek dari logonya"},
	"surah":             {"Tebak Surah", "Tebak nama surah Al-Qur'an"},
	"siapakahaku":       {"Siapakah Aku", "Tebak jawabannya dari ciri-ciri"},
	"tebakhewan":        {"Tebak Hewan", "Tebak nama hewan"},
	"tebaklirik":        {"Tebak Lirik", "Lengkapi potongan lirik lagu"},
	"lengkapikalimat":   {"Lengkapi Kalimat", "Isi bagian kalimat yang kosong"},
	"maths":             {"Matematika", "Hitung jawaban soal angka"},
	"cc-sd":             {"Cerdas Cermat SD", "Soal pelajaran sekolah dasar"},
	"tebaktebakan":      {"Tebak-tebakan", "Tebakan ringan dan lucu"},
	"tebakgame":         {"Tebak Game", "Tebak judul game"},
	"karakter-freefire": {"Karakter Free Fire", "Tebak nama karakter Free Fire"},
	"tebakkartun":       {"Tebak Kartun", "Tebak nama tokoh kartun"},
	"tebakheroml":       {"Tebak Hero MLBB", "Tebak nama hero Mobile Legends"},
	"tebakjkt":          {"Tebak JKT48", "Tebak nama anggota JKT48"},
	"tebaklagu":         {"Tebak Lagu", "Tebak judul lagu"},
	"tekateki":          {"Teka-teki", "Jawab teka-teki singkat"},
	"susunkata":         {"Susun Kata", "Susun huruf acak menjadi kata"},
	"kabupaten":         {"Tebak Kabupaten", "Tebak nama kabupaten"},
	"tebakwarna":        {"Tebak Warna", "Uji ketelitian melihat warna"},
	"tebakbenda":        {"Tebak Benda", "Tebak nama benda"},
	"tebakemoji":        {"Tebak Emoji", "Tebak arti rangkaian emoji"},
}

var imageSourceLabels = map[string]choiceLabel{
	"pinterest": {"Pinterest", "Ide dan inspirasi visual"},
	"google":    {"Google", "Hasil gambar Google"},
	"bing":      {"Bing", "Hasil gambar Bing"},
	"pixiv":     {"Pixiv", "Ilustrasi anime dan manga"},
	"danbooru":  {"Danbooru", "Fanart anime, kata kunci Inggris"},
	"yande":     {"Yande", "Ilustrasi anime, kata kunci Inggris"},
	"konachan":  {"Konachan", "Ilustrasi anime, kata kunci Inggris"},
	"safebooru": {"Safebooru", "Fanart anime yang aman"},
	"openverse": {"Openverse", "Foto berlisensi bebas"},
	"wikimedia": {"Wikimedia", "Foto dan arsip Wikimedia Commons"},
	"wallpaper": {"Wallpaper", "Latar layar ponsel dan komputer"},
	"waifu":     {"Waifu", "Gambar waifu acak"},
}

var canvasStyleLabels = map[string]choiceLabel{
	"welcome":   {"Selamat Datang", "Kartu untuk anggota baru"},
	"goodbye":   {"Selamat Tinggal", "Kartu untuk anggota yang keluar"},
	"level-up":  {"Naik Level", "Kartu kenaikan level"},
	"quote":     {"Kutipan", "Kartu kata-kata"},
	"beautiful": {"Beautiful", "Meme lukisan yang dikagumi"},
	"facepalm":  {"Facepalm", "Meme tepuk jidat"},
	"kiss":      {"Kiss", "Gambar dua orang berciuman"},
	"batslap":   {"Bat Slap", "Meme Batman menampar Robin"},
	"affect":    {"Affect", "Meme pengaruh pada bayi"},
	"ship":      {"Ship", "Kartu kecocokan dua orang"},
	"circle":    {"Lingkaran", "Potong gambar menjadi lingkaran"},
	"greyscale": {"Hitam Putih", "Hilangkan warna gambar"},
	"invert":    {"Warna Terbalik", "Balik semua warna gambar"},
	"darkness":  {"Gelap", "Gelapkan gambar"},
	"meme":      {"Meme", "Gambar dengan teks meme"},
	"nasa-name": {"Nama Gaya NASA", "Tulis nama dari citra satelit"},
}

var catalogSourceLabels = map[string]choiceLabel{
	"spotify":         {"Spotify", "Lagu di Spotify"},
	"soundcloud":      {"SoundCloud", "Lagu di SoundCloud"},
	"applemusic":      {"Apple Music", "Lagu di Apple Music"},
	"recipe":          {"Resep", "Resep masakan"},
	"npm":             {"npm", "Paket JavaScript"},
	"pypi":            {"PyPI", "Paket Python"},
	"device":          {"Perangkat", "Spesifikasi ponsel dan gadget"},
	"font":            {"Font", "Jenis huruf"},
	"sticker":         {"Stiker", "Paket stiker"},
	"job":             {"Lowongan", "Lowongan kerja"},
	"chord":           {"Chord", "Kunci gitar lagu"},
	"sound":           {"Efek Suara", "Potongan suara pendek"},
	"capcut-template": {"Templat CapCut", "Templat edit video"},
	"wikipedia":       {"Wikipedia", "Artikel ensiklopedia"},
	"youtube":         {"YouTube", "Video di YouTube"},
	"tiktok":          {"TikTok", "Video di TikTok"},
}

var gameDataLabels = map[string]choiceLabel{
	"build":      {"Build Hero", "Rekomendasi item untuk satu hero"},
	"counter":    {"Counter Hero", "Hero yang kuat melawan satu hero"},
	"tier":       {"Tier Hero", "Peringkat kekuatan hero"},
	"equipment":  {"Item", "Daftar item dan efeknya"},
	"synergy":    {"Sinergi Hero", "Pasangan hero yang cocok"},
	"damage":     {"Damage Hero", "Data damage hero"},
	"pokemon":    {"Pokémon", "Data dan gambar Pokémon"},
	"dragonball": {"Dragon Ball", "Data karakter Dragon Ball"},
	"giveaway":   {"Giveaway", "Hadiah game yang sedang dibagikan"},
	"free-game":  {"Game Gratis", "Game yang bisa dimainkan gratis"},
}

var imageStyleLabels = map[string]choiceLabel{
	"naruto":      {"Naruto", "Tokoh anime Naruto"},
	"statue":      {"Patung", "Patung batu"},
	"disney3d":    {"Disney 3D", "Kartun Disney tiga dimensi"},
	"disney3d_ip": {"Karakter 3D", "Karakter mainan tiga dimensi"},
	"disneypixar": {"Disney Pixar", "Tokoh film Pixar"},
	"disney":      {"Disney", "Kartun Disney klasik"},
	"luffy":       {"Luffy", "Tokoh One Piece bertopi jerami"},
	"cyberpunk":   {"Cyberpunk", "Dunia futuristik penuh neon"},
	"wangdong":    {"Wangdong", "Tokoh animasi 3D Tiongkok"},
	"cartoon":     {"Kartun", "Gambar kartun"},
	"hitamkan":    {"Kulit Hitam", "Ubah warna kulit menjadi hitam"},
	"putihkan":    {"Kulit Putih", "Ubah warna kulit menjadi putih"},
	"merahkan":    {"Kulit Merah", "Ubah warna kulit menjadi merah"},
	"orenkan":     {"Kulit Oranye", "Ubah warna kulit menjadi oranye"},
	"kuningkan":   {"Kulit Kuning", "Ubah warna kulit menjadi kuning"},
	"hijaukan":    {"Kulit Hijau", "Ubah warna kulit menjadi hijau"},
	"birukan":     {"Kulit Biru", "Ubah warna kulit menjadi biru"},
	"ungukan":     {"Kulit Ungu", "Ubah warna kulit menjadi ungu"},
	"gelapkan":    {"Kulit Gelap", "Ubah warna kulit menjadi lebih gelap"},
	"ironman":     {"Iron Man", "Pakai kostum Iron Man"},
	"chibi":       {"Chibi", "Anime mungil berkepala besar"},
	"ghibli":      {"Ghibli", "Animasi Studio Ghibli"},
	"tofigur":     {"Figur Mainan", "Figur koleksi di atas meja"},
}

var voiceLabels = map[string]choiceLabel{
	"thomas_shelby": {"Thomas Shelby", "Tokoh serial Peaky Blinders"},
	"michi_jkt48":   {"Michi JKT48", "Anggota JKT48"},
	"boboiboy":      {"BoBoiBoy", "Tokoh kartun BoBoiBoy"},
	"keqing":        {"Keqing", "Karakter Genshin Impact"},
	"raiden":        {"Raiden", "Karakter Genshin Impact"},
	"anya":          {"Anya", "Tokoh anime Spy x Family"},
	"nokotan":       {"Nokotan", "Tokoh anime My Deer Friend Nokotan"},
	"yanami_anna":   {"Yanami Anna", "Tokoh anime Makeine"},
	"yanzgpt":       {"YanzGPT", ""},
}

// labelFor falls back to the readable token, so a new service option still
// shows up without a table entry.
func labelFor(labels map[string]choiceLabel, token string) choiceLabel {
	if label, ok := labels[strings.ToLower(token)]; ok {
		return label
	}
	return choiceLabel{title: resultCardLabel(strings.NewReplacer("-", " ", "_", " ").Replace(token))}
}

// labelledChoices offers command options by name and purpose.
func labelledChoices(labels map[string]choiceLabel, command string, tokens []string) []RhinAPIChoice {
	choices := make([]RhinAPIChoice, 0, len(tokens))
	for _, token := range tokens {
		label := labelFor(labels, token)
		choices = append(choices, RhinAPIChoice{Title: label.title, Description: label.purpose, Command: command, RawArgs: token})
	}
	return choices
}
