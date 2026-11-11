package main

import("bytes";"os";"testing")

func TestRoundTripVP8VP8LAnimated(t *testing.T){
	for _,name:=range []string{"fixtures-vp8.webp","fixtures-vp8l.webp","fixtures-animated.webp"}{
		t.Run(name,func(t *testing.T){
			src,e:=os.ReadFile(name);if e!=nil{t.Fatal(e)}
			cs,e:=parseContainer(src);if e!=nil{t.Fatal(e)}
			ex,e:=buildEXIF(StickerMetadata{Packname:"rhinzu pack",Author:"rhin"});if e!=nil{t.Fatal(e)}
			got,e:=injectEXIF(src,ex);if e!=nil{t.Fatal(e)}
			out,e:=parseContainer(got);if e!=nil{t.Fatal(e)}
			if string(out[0].FourCC)!="VP8X" || string(out[len(out)-1].FourCC)!="EXIF" {
				t.Fatalf("expected VP8X first and EXIF last, got first=%s last=%s", out[0].FourCC, out[len(out)-1].FourCC)
			}
			j, e := parseStickerJSON(out[len(out)-1].Data); if e != nil { t.Fatal(e) }
			if j["sticker-pack-name"]!="rhinzu pack"||j["sticker-pack-publisher"]!="rhin"{t.Fatalf("unexpected metadata %#v",j)}
			for _,c:=range cs{if c.FourCC=="EXIF"{continue}
				found:=false
				for _,d:=range out{if c.FourCC==d.FourCC{
					if c.FourCC=="VP8X"{
						if len(d.Data)>=1&&(d.Data[0]&0x08)==0{t.Fatalf("VP8X EXIF flag not set")};found=true;break}
					if bytes.Equal(c.Data,d.Data){found=true;break}
				}}
				if !found{t.Fatalf("chunk %q data changed",c.FourCC)}
			}
		})
	}
}

func TestEXIFBasicFields(t *testing.T) {
	ex, e := buildEXIF(StickerMetadata{Packname: "pack", Author: "auth", Categories: []string{"😀"}})
	if e != nil {
		t.Fatal(e)
	}
	// 22-byte header: II*\0 | IFD offset 8 | entry count 1 | tag 0x5741 (UserComment) | type 7 (UNDEFINED)
	if len(ex) < 22 || !bytes.Equal(ex[:4], []byte("II*\x00")) || ex[8] != 1 || ex[9] != 0 {
		t.Fatalf("unexpected EXIF header: %x", ex[:min(len(ex), 22)])
	}
	if !bytes.Equal(ex[10:14], []byte{0x41, 0x57, 7, 0}) {
		t.Fatalf("expected tag 0x5741 type 7, got %x", ex[10:14])
	}
	jsonLen := int(ex[14]) | int(ex[15])<<8 | int(ex[16])<<16 | int(ex[17])<<24
	dataOff := int(ex[18]) | int(ex[19])<<8 | int(ex[20])<<16 | int(ex[21])<<24
	if dataOff != 22 || 22+jsonLen != len(ex) {
		t.Fatalf("extent mismatch: off=%d len=%d total=%d", dataOff, jsonLen, len(ex))
	}
	j, err := parseStickerJSON(ex)
	if err != nil {
		t.Fatal(err)
	}
	if j["emojis"] == nil || j["sticker-pack-name"] != "pack" || j["sticker-pack-publisher"] != "auth" {
		t.Fatalf("unexpected metadata %#v", j)
	}
}

func TestParseStickerJSONRejectsBadInput(t *testing.T) {
	if _, err := parseStickerJSON([]byte{0, 1, 2}); err == nil {
		t.Fatal("expected error on truncated input")
	}
	if _, err := parseStickerJSON(nil); err == nil {
		t.Fatal("expected error on nil input")
	}
}

func TestEXIFMatchesV1Golden(t *testing.T) {
	got, e := buildEXIF(StickerMetadata{Packname: "rhinzu pack", Author: "rhin"})
	if e != nil {
		t.Fatal(e)
	}
	want := []byte{0x49, 0x49, 0x2a, 0, 8, 0, 0, 0, 1, 0, 0x41, 0x57, 7, 0, 0x82, 0, 0, 0, 0x16, 0, 0, 0}
	want = append(want, []byte(`{"sticker-pack-id":"https://github.com/imlangley","sticker-pack-name":"rhinzu pack","sticker-pack-publisher":"rhin","emojis":[""]}`)...)
	if !bytes.Equal(got, want) {
		t.Fatalf("not v1 golden: got %x", got)
	}
}

