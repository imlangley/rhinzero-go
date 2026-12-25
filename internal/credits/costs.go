// costs.go — O(1) static price table, one entry per command. An alias has no
// price of its own: the dispatcher bills the command it belongs to (operator
// decision 2026-12-24; v1 billed the typed word).
package credits

import "strings"

// CostSpec describes the cost of one command invocation.
type CostSpec struct {
	Cost               int
	Category           string // "ai" | "media" | "download" | "status" | "utility"
	DefaultRefundRatio float64
	ExemptReadOnly     bool // true when Cost == 0
}

// zeroCostCommands — read-only / status commands from v1 ZERO_COST_COMMANDS Set.
// These cost 0 regardless of any other mapping.
var zeroCostCommands = map[string]struct{}{
	"menu": {}, "profile": {}, "pricing": {}, "affinity": {}, "affinitylist": {},
	"setaffinity": {}, "setplan": {}, "addcredit": {}, "resetcredit": {},
	"docinfo": {}, "getchid": {}, "statistic": {}, "ytdlpstatus": {},
	"group": {}, "kick": {}, "promote": {}, "warn": {}, "warn_confirm": {},
	"warnlist": {}, "unwarn": {}, "resetwarn": {}, "setname": {}, "setdesc": {},
	"antilink": {}, "antitoxic": {}, "setwelcome": {}, "schedule": {}, "afk": {},
	"bancmd": {}, "unbancmd": {}, "inviteinfo": {}, "infogc": {}, "getpp": {},
	"getppgc": {}, "set": {}, "setdata": {}, "getdata": {}, "deldata": {},
	"reloadevents": {}, "listuser": {}, "cekapikey": {}, "online": {},
	"offline": {}, "setabout": {}, "tagbot": {}, "jawab": {}, "batalkuis": {},
	"memory":       {}, // private self-service fact inspection/deletion
	"ai_choice":    {}, // opaque control click; the nested action bills itself
	"rhinapi_pick": {}, // cached navigation is free; the nested action bills itself
}

// commandCosts — entries from v1 COMMAND_COSTS Map (exact values).
var commandCosts = map[string]CostSpec{
	"rhin":            {Cost: 1, Category: "ai"},
	"docask":          {Cost: 5, Category: "ai"},
	"txt2img":         {Cost: 35, Category: "media"},
	"imageedit":       {Cost: 20, Category: "media"},
	"aiedit":          {Cost: 20, Category: "media"},
	"aipreset":        {Cost: 20, Category: "media"},
	"ai_confirm":      {Cost: 0, Category: "status", ExemptReadOnly: true},
	"transcribe":      {Cost: 5, Category: "ai"},
	"whatmusic":       {Cost: 5, Category: "ai"},
	"elevenlabs":      {Cost: 8, Category: "media"},
	"voice":           {Cost: 8, Category: "media"},
	"gtts":            {Cost: 2, Category: "utility"},
	"remini":          {Cost: 8, Category: "media"},
	"enhance":         {Cost: 8, Category: "media"},
	"vhd":             {Cost: 20, Category: "media"},
	"removebg":        {Cost: 8, Category: "media"},
	"objectdetection": {Cost: 5, Category: "media"},
	"soundsticker":    {Cost: 1, Category: "media"},
	"ssweb":           {Cost: 5, Category: "download"},
	"tiktok":          {Cost: 2, Category: "download"},
	"pinterestdl":     {Cost: 2, Category: "download"},
	"instagramdl":     {Cost: 3, Category: "download"},
	"facebookdl":      {Cost: 3, Category: "download"},
	"ytdlp":           {Cost: 4, Category: "download"},
	"game":            {Cost: 1, Category: "utility"},
	"kuis":            {Cost: 1, Category: "utility"},
	"mlbb":            {Cost: 1, Category: "utility"},
	"kataloggame":     {Cost: 1, Category: "utility"},
	"carigambar":      {Cost: 2, Category: "media"},
	"stalk":           {Cost: 2, Category: "utility"},
	"cektiktok":       {Cost: 2, Category: "utility"},
	"cekinstagram":    {Cost: 2, Category: "utility"},
	"cektwitter":      {Cost: 2, Category: "utility"},
	"cekgithub":       {Cost: 2, Category: "utility"},
	"cekyoutube":      {Cost: 2, Category: "utility"},
	"cekdiscord":      {Cost: 2, Category: "utility"},
	"cekmlbb":         {Cost: 2, Category: "utility"},
	"cekfacebook":     {Cost: 2, Category: "utility"},
	"cekroblox":       {Cost: 2, Category: "utility"},
	"cekfreefire":     {Cost: 2, Category: "utility"},
	"cekpinterest":    {Cost: 2, Category: "utility"},
	"cekthreads":      {Cost: 2, Category: "utility"},
	"cekspotify":      {Cost: 2, Category: "utility"},
	"cekgenshin":      {Cost: 2, Category: "utility"},
	"cekhok":          {Cost: 2, Category: "utility"},
	"cekcoc":          {Cost: 2, Category: "utility"},
	"cek8ballpool":    {Cost: 2, Category: "utility"},
	"cekstumbleguys":  {Cost: 2, Category: "utility"},
	"cari":            {Cost: 1, Category: "utility"},
	"carivideo":       {Cost: 3, Category: "download"},
	"kbbi":            {Cost: 1, Category: "utility"},
	"anime":           {Cost: 1, Category: "utility"},
	"komik":           {Cost: 1, Category: "utility"},
	"film":            {Cost: 1, Category: "utility"},
	"drama":           {Cost: 1, Category: "utility"},
	"cuaca":           {Cost: 1, Category: "utility"},
	"gempa":           {Cost: 1, Category: "utility"},
	"libur":           {Cost: 1, Category: "utility"},
	"krl":             {Cost: 1, Category: "utility"},
	"tv":              {Cost: 1, Category: "utility"},
	"berita":          {Cost: 1, Category: "utility"},
	"shalat":          {Cost: 1, Category: "utility"},
	"quran":           {Cost: 1, Category: "utility"},
	"hadis":           {Cost: 1, Category: "utility"},
	"kitab":           {Cost: 1, Category: "utility"},
	"islami":          {Cost: 1, Category: "utility"},
	"lokasi":          {Cost: 1, Category: "utility"},
	"bola":            {Cost: 1, Category: "utility"},
	"kripto":          {Cost: 1, Category: "utility"},
	"primbon":         {Cost: 1, Category: "utility"},
	"radio":           {Cost: 1, Category: "utility"},
	"random":          {Cost: 1, Category: "utility"},
	"qr":              {Cost: 1, Category: "utility"},
	"whois":           {Cost: 1, Category: "utility"},
	"aksara":          {Cost: 1, Category: "utility"},
	"ocr":             {Cost: 5, Category: "media"},
	"deskripsikan":    {Cost: 5, Category: "media"},
	"terjemahkan":     {Cost: 5, Category: "media"},
	"deteksi":         {Cost: 5, Category: "media"},
	"subtitleyt":      {Cost: 5, Category: "media"},
	"colorize":        {Cost: 8, Category: "media"},
	"unblur":          {Cost: 8, Category: "media"},
	"clay":            {Cost: 8, Category: "media"},
	"zombie":          {Cost: 8, Category: "media"},
	"baby":            {Cost: 8, Category: "media"},
	"editfilter":      {Cost: 8, Category: "media"},
	"kompresvideo":    {Cost: 15, Category: "media"},
	"canvas":          {Cost: 2, Category: "media"},
	"igqc":            {Cost: 2, Category: "media"},
	"ttqc":            {Cost: 2, Category: "media"},
	"textpro":         {Cost: 2, Category: "media"},
	"photooxy":        {Cost: 2, Category: "media"},
	"ephoto360":       {Cost: 2, Category: "media"},
	"threadsdl":       {Cost: 3, Category: "download"},
	"colong":          {Cost: 1, Category: "utility"},
	"colongplay":      {Cost: 1, Category: "utility"},
	"ytdl":            {Cost: 5, Category: "download"},
	"ytmp4":           {Cost: 5, Category: "download"},
	"ytmp3":           {Cost: 4, Category: "download"},
	"ytm4a":           {Cost: 4, Category: "download"},
	"playvn":          {Cost: 4, Category: "download"},
	"spotify":         {Cost: 4, Category: "download"},
	"mediafire":       {Cost: 4, Category: "download"},
	"gitclone":        {Cost: 5, Category: "download"},
	"pin":             {Cost: 2, Category: "download"},
	"pinstik":         {Cost: 2, Category: "download"},
	"gis":             {Cost: 2, Category: "download"},
	"pinvid":          {Cost: 3, Category: "download"},
	"safebooru":       {Cost: 2, Category: "download"},
	"danbooru":        {Cost: 3, Category: "download"},
	"pixiv":           {Cost: 3, Category: "download"},
	"yande":           {Cost: 2, Category: "download"},
	"konachan":        {Cost: 2, Category: "download"},
	"bing":            {Cost: 2, Category: "download"},
	"wikimedia":       {Cost: 2, Category: "download"},
	"wallpaper":       {Cost: 2, Category: "download"},
	"waifu":           {Cost: 1, Category: "media"},
	"neko":            {Cost: 1, Category: "media"},
	"openimg":         {Cost: 2, Category: "media"},
	"lyrics":          {Cost: 1, Category: "utility"},
	"animesearch":     {Cost: 2, Category: "utility"},
	"tmpfile":         {Cost: 1, Category: "utility"},
	"catbox":          {Cost: 1, Category: "utility"},
	"tourl":           {Cost: 2, Category: "utility"},
	"s":               {Cost: 0, Category: "status", ExemptReadOnly: true},
	"swm":             {Cost: 1, Category: "media"},
	"smeme":           {Cost: 1, Category: "media"},
	"qc":              {Cost: 1, Category: "media"},
	"brat":            {Cost: 1, Category: "media"},
	"iqc":             {Cost: 1, Category: "media"},
	"ngl":             {Cost: 1, Category: "media"},
	"emojimix":        {Cost: 1, Category: "media"},
	"pinkgreen":       {Cost: 1, Category: "media"},
	"burik":           {Cost: 1, Category: "media"},
	"triggered":       {Cost: 2, Category: "media"},
	"toimage":         {Cost: 0, Category: "status", ExemptReadOnly: true},
	"textdoc":         {Cost: 0, Category: "status", ExemptReadOnly: true},
	"webp2jpg":        {Cost: 1, Category: "media"},
	"tomp3":           {Cost: 2, Category: "media"},
	"tomp4":           {Cost: 3, Category: "media"},
	"pdftext":         {Cost: 1, Category: "ai"},
	"pack":            {Cost: 1, Category: "media"},
	"getviewonce":     {Cost: 1, Category: "utility"},
	"tagall":          {Cost: 1, Category: "utility"},
	"listgc":          {Cost: 1, Category: "utility"},
	"closetime":       {Cost: 1, Category: "utility"},
	"leave":           {Cost: 1, Category: "utility"},
}

// CommandCost returns the price of a command by its canonical route name. An
// empty name is free; a name without an entry costs 1.
func CommandCost(cmd string) CostSpec {
	key := strings.ToLower(strings.TrimSpace(cmd))
	if key == "" {
		return CostSpec{Cost: 0, Category: "status", ExemptReadOnly: true}
	}
	if _, ok := zeroCostCommands[key]; ok {
		return CostSpec{Cost: 0, Category: "status", ExemptReadOnly: true}
	}
	spec, ok := commandCosts[key]
	if !ok {
		// Unknown commands carry a default cost of 1 (v1 fallback).
		spec = CostSpec{Cost: 1, Category: "ai"}
	}
	if own := ownPrices.Load(); own != nil {
		if cost, ok := own.commands[key]; ok {
			spec.Cost, spec.ExemptReadOnly = cost, cost == 0
		}
	}
	return spec
}
