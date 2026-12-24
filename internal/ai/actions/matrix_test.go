package actions

// matrix_test.go — CP3: every finite catalog action is classified as a
// composition PRODUCER, a CONSUMER, a delivery/NATIVE action, an inventory-only
// declaration, or an explicit terminal/no-compatible action with a reason. The
// test fails if any offered action is unclassified, so the matrix cannot silently
// drift when the catalog changes.

import (
	"slices"
	"testing"
)

// validArtifactKinds is the closed set of artifact kinds a spec may declare.
var validArtifactKinds = map[string]bool{
	"url": true, "text": true, "image": true, "video": true,
	"audio": true, "document": true, "sticker": true,
}

// noCompatibleReason documents why an offered action that does not participate in
// compatible composition has no consumable/produced artifact. These are terminal
// deliveries, role-gated mutations or pure look-ups whose output is a chat
// message, not a reusable value.
var noCompatibleReason = map[string]string{
	"menu":       "terminal UI delivery",
	"pack":       "lists or sends sticker packs, terminal",
	"opengroup":  "role-gated group mutation, terminal",
	"closegroup": "role-gated group mutation, terminal",
	"kick":       "role-gated group mutation behind a one-tap confirmation, terminal",
	"promote":    "role-gated group mutation behind a one-tap confirmation, terminal",
	"demote":     "role-gated group mutation behind a one-tap confirmation, terminal",
	"grouplink":  "role-gated group read, terminal",
	"add":        "role-gated group mutation behind a one-tap confirmation, terminal",
	"toggle":     "role-gated group setting mutation, terminal",
	"resetlink":  "role-gated group mutation, terminal",

	"setwelcome":    "role-gated group mutation behind a one-tap confirmation, terminal",
	"closetime":     "role-gated group mutation behind a one-tap confirmation, terminal",
	"schedule":      "role-gated group mutation behind a one-tap confirmation, terminal",
	"schedule_list": "role-gated group read, terminal",
	"warn":          "role-gated group mutation behind a one-tap confirmation, terminal",
	"unwarn":        "role-gated group mutation behind a one-tap confirmation, terminal",
	"resetwarn":     "role-gated group mutation behind a one-tap confirmation, terminal",
	"warnlist":      "role-gated group read, terminal",
	"infogc":        "group read, terminal",
	"afk":           "sender status, terminal",
	"memory":        "private read, terminal",
	"profile":       "sender read, terminal",
	"stats":         "bot read, terminal",
	"reactionmenu":  "terminal UI delivery",
	"getchid":       "terminal chat delivery",
	"hextorgba":     "terminal chat delivery",
	"rgbatohex":     "terminal chat delivery",
	"iqc":           "terminal image delivery",
}

func init() {
	const reason = "RhinAPI terminal chat delivery; no compatible artifact/ref contract declared"
	for _, source := range []string{
		"rhinapi_stalk", "rhinapi_cari", "rhinapi_carivideo", "rhinapi_kbbi",
		"rhinapi_catalog_anime", "rhinapi_catalog_komik", "rhinapi_catalog_film", "rhinapi_catalog_drama",
		"rhinapi_mlbbapi", "rhinapi_gameapi", "rhinapi_kuis", "rhinapi_jawab", "rhinapi_batalkuis",
		"rhinapi_info_cuaca", "rhinapi_info_gempa", "rhinapi_info_libur", "rhinapi_info_krl", "rhinapi_info_tv",
		"rhinapi_info_berita", "rhinapi_info_shalat", "rhinapi_info_quran", "rhinapi_info_hadis",
		"rhinapi_info_kitab", "rhinapi_info_islami", "rhinapi_info_lokasi", "rhinapi_info_bola",
		"rhinapi_info_kripto", "rhinapi_info_primbon", "rhinapi_info_radio", "rhinapi_info_random",
		"rhinapi_info_whois", "rhinapi_info_aksara", "rhinapi_info_qr",
		"rhinapi_media_ocr", "rhinapi_media_describe", "rhinapi_media_translate", "rhinapi_media_detect_text",
		"rhinapi_media_colorize", "rhinapi_media_unblur", "rhinapi_media_clay", "rhinapi_media_zombie",
		"rhinapi_media_baby", "rhinapi_media_editfilter",
		"rhinapi_media_subtitle_youtube", "rhinapi_media_canvas", "rhinapi_media_igqc", "rhinapi_media_ttqc",
		"rhinapi_media_textpro", "rhinapi_media_photooxy", "rhinapi_media_ephoto360", "rhinapi_threads",
	} {
		noCompatibleReason[source] = reason
	}
}

func TestCompositionMatrixCoverage(t *testing.T) {
	// Every consumer/producer kind must be a known artifact kind.
	for _, d := range All() {
		for _, k := range d.Consumes {
			if !validArtifactKinds[k] {
				t.Errorf("%s consumes unknown artifact kind %q", d.Source, k)
			}
		}
		for _, k := range d.Produces {
			if !validArtifactKinds[k] {
				t.Errorf("%s produces unknown artifact kind %q", d.Source, k)
			}
		}
	}

	// Every offered action must be a composition participant, a delivery/native
	// action, or an explicit terminal/no-compatible action with a reason.
	for _, d := range All() {
		if d.Output || d.Native {
			continue
		}
		if len(d.Consumes) > 0 || len(d.Produces) > 0 {
			continue
		}
		if _, ok := noCompatibleReason[d.Source]; !ok {
			t.Errorf("%s is neither a composition participant nor a documented terminal/no-compatible action", d.Source)
		}
	}
}

// TestCompositionCoreFamilies pins the operator-required families: URL->download,
// audio->transcript, transcript->text/voice, PDF->text/voice and media->media each
// have a real producer and a compatible consumer.
func TestCompositionCoreFamilies(t *testing.T) {
	bySource := make(map[string]Descriptor, len(catalog))
	for _, d := range catalog {
		bySource[d.Source] = d
	}
	consumes := func(source, kind string) bool {
		return slices.Contains(bySource[source].Consumes, kind)
	}
	produces := func(source, kind string) bool {
		return slices.Contains(bySource[source].Produces, kind)
	}

	// URL producers feed URL consumers (download/search).
	for _, src := range []string{"yt", "tt", "ig", "fb", "x", "rd", "sc", "pinterestdl", "ytdlp"} {
		if !consumes(src, "url") || !produces(src, "url") {
			t.Errorf("%s must consume+produce url", src)
		}
	}
	// Downloaders deliver media, not just a URL: the outbound ACK capture gate
	// only records a payload whose kind the stage declares, so a missing media
	// kind silently drops the artifact and no sticker/meme consumer becomes
	// eligible for the next round.
	for _, src := range []string{"yt", "tt", "ig", "fb", "x", "rd", "pinterestdl", "ytdlp"} {
		if !produces(src, "video") {
			t.Errorf("%s must declare produced video or its ACK capture is dropped", src)
		}
	}
	if !produces("sc", "audio") {
		t.Error("sc must declare produced audio or its ACK capture is dropped")
	}
	// Audio -> transcript -> text/voice.
	if !consumes("transcribe", "audio") || !produces("transcribe", "text") {
		t.Error("transcribe must consume audio and produce text")
	}
	if !consumes("textdoc", "text") || !produces("textdoc", "document") {
		t.Error("textdoc must consume text and produce a document")
	}
	if !consumes("voice", "text") || !produces("voice", "audio") {
		t.Error("voice must consume text and produce audio")
	}
	// PDF/document -> text/answer/voice.
	if !consumes("docask", "document") || !produces("docask", "text") {
		t.Error("docask must consume a document and produce text")
	}
	if !consumes("pdftext", "document") || !produces("pdftext", "text") {
		t.Error("pdftext must consume a document and produce text")
	}
	// Media -> media chains.
	for _, pair := range [][2]string{{"sticker", "image"}, {"sticker", "video"}, {"convert_media", "video"}, {"videoenhance", "video"}} {
		if !consumes(pair[0], pair[1]) {
			t.Errorf("%s must consume %s", pair[0], pair[1])
		}
	}
	// tourl turns produced media into a trusted URL.
	if !consumes("tourl", "image") || !produces("tourl", "url") {
		t.Error("tourl must consume media and produce url")
	}
}
