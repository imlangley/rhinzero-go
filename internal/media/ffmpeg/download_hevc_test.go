package ffmpeg

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
)

func TestParseFrameRate(t *testing.T) {
	cases := []struct {
		in   string
		want float64
		ok   bool
	}{
		{"60/1", 60, true},
		{"30000/1001", 30000.0 / 1001.0, true},
		{"0/0", 0, false},
		{"-1/1", 0, false},
		{"60", 0, false},
		{"", 0, false},
	}
	for _, tc := range cases {
		got, ok := parseFrameRate(tc.in)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("parseFrameRate(%q) = %v,%v want %v,%v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestFrameRatesClose(t *testing.T) {
	if !frameRatesClose(60, 60) {
		t.Fatal("identical rates not close")
	}
	if !frameRatesClose(30000.0/1001.0, 29.97) {
		t.Fatal("NTSC 29.97 forms not close")
	}
	if frameRatesClose(60, 30) {
		t.Fatal("60 and 30 treated as close")
	}
	if frameRatesClose(0, 30) || frameRatesClose(30, 0) {
		t.Fatal("zero rate treated as close")
	}
}

func TestFirstValidFrameRate(t *testing.T) {
	if got := firstValidFrameRate("0/0", "30/1"); got != "30/1" {
		t.Fatalf("fallback = %q", got)
	}
	if got := firstValidFrameRate("60/1", "30/1"); got != "" {
		t.Fatalf("VFR disagreement = %q, want empty", got)
	}
	if got := firstValidFrameRate("", ""); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

// TestParseFFprobeHexDump pins the -show_data format: an address, hex groups,
// a double-space separator, then an ASCII rendering that is never data.
func TestParseFFprobeHexDump(t *testing.T) {
	dump := "\n" +
		"00000000: 0101 4000 0000 0000 0000 0000 0000 0000  ..@.............\r\n" +
		"00000010: dead beef 0102 0304 0506 0708 090a 0b0c  deadbeef........\n"
	got, err := parseFFprobeHexDump(dump)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := []byte{
		0x01, 0x01, 0x40, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0xde, 0xad, 0xbe, 0xef, 0x01, 0x02, 0x03, 0x04,
		0x05, 0x06, 0x07, 0x08, 0x09, 0x0a, 0x0b, 0x0c,
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("decoded %x, want %x", got, want)
	}

	// The ASCII column may itself look like hex; only the hex column counts.
	ascii := "00000000: 0101 4000  deadbeef0102"
	if got, err := parseFFprobeHexDump(ascii); err != nil || !bytes.Equal(got, want[:4]) {
		t.Fatalf("ascii column decoded: %x, %v", got, err)
	}
}

func TestParseFFprobeHexDumpRejects(t *testing.T) {
	cases := map[string]string{
		"missing colon":      "0000000 0101",
		"non-hex address":    "zzzzzzzz: 0101",
		"odd hex length":     "00000000: 010",
		"non-hex data":       "00000000: 01zz",
		"address gap":        "00000000: 0101\n00000010: 0202",
		"address not first":  "00000010: 0101",
		"truncated JSON-ish": "00000000:",
	}
	for name, dump := range cases {
		if _, err := parseFFprobeHexDump(dump); err == nil {
			t.Fatalf("%s: dump %q was accepted", name, dump)
		}
	}
	if got, err := parseFFprobeHexDump(""); err != nil || len(got) != 0 {
		t.Fatalf("empty dump = %x, %v", got, err)
	}
}

func TestParseFFprobeHexDumpCapsExtradata(t *testing.T) {
	var dump strings.Builder
	for off := 0; off <= maxHEVCExtradataBytes; off += 16 {
		fmt.Fprintf(&dump, "%08x: %s\n", off, strings.Repeat("00 ", 16))
	}
	if _, err := parseFFprobeHexDump(dump.String()); err == nil {
		t.Fatal("oversized extradata was accepted")
	}
}

// TestFirstHEVCExtradata covers the combined probe's hvcC extraction: only the
// first video stream's HEVC record is decoded; another codec, an empty record or
// no video stream yields nothing, and a malformed dump is an error.
func TestFirstHEVCExtradata(t *testing.T) {
	got, err := firstHEVCExtradata([]mp4ProbeStream{
		{CodecType: "audio", CodecName: "aac", Extradata: "00000000: 0101"},
		{CodecType: "video", CodecName: "hevc", Extradata: "00000000: 0101 4000"},
	})
	if err != nil || !bytes.Equal(got, []byte{1, 1, 0x40, 0}) {
		t.Fatalf("hevc extradata = %x %v", got, err)
	}
	for name, in := range map[string][]mp4ProbeStream{
		"no video":      {{CodecType: "audio", CodecName: "aac"}},
		"other codec":   {{CodecType: "video", CodecName: "h264", Extradata: "00000000: 0101"}},
		"empty record":  {{CodecType: "video", CodecName: "hevc"}},
		"empty streams": nil,
	} {
		if got, err := firstHEVCExtradata(in); err != nil || got != nil {
			t.Fatalf("%s: extradata = %x %v, want none", name, got, err)
		}
	}
	if _, err := firstHEVCExtradata([]mp4ProbeStream{
		{CodecType: "video", CodecName: "hevc", Extradata: "not a dump"},
	}); err == nil {
		t.Fatal("malformed hexdump accepted")
	}
}

// hevcPTLByte packs the profile byte the way hvcC and the PTL share it.
func hevcPTLByte(p hevcPTL) byte {
	b := byte(p.profileSpace<<6) | byte(p.profileIDC&0x1f)
	if p.highTier {
		b |= 0x20
	}
	return b
}

// hevcTestNALWithHeader is hevcTestNAL with explicit NAL header bytes, so tests
// can break one header field at a time.
func hevcTestNALWithHeader(nalType byte, ptl hevcPTL, header0, header1 byte) []byte {
	offset := 6
	if nalType == 33 {
		offset = 3
	}
	rbsp := make([]byte, offset+13)
	rbsp[0] = header0
	rbsp[1] = header1
	if nalType == 32 {
		rbsp[2] = 0x0c // vps id 0, base layer internal+available
		rbsp[3] = 0x01 // one layer, no sub-layers, temporal nesting on
		rbsp[4] = 0xff // reserved 0xffff before the PTL
		rbsp[5] = 0xff
	} else {
		rbsp[2] = 0x01 // sps id 0, no sub-layers, temporal nesting on
	}
	rbsp[offset] = hevcPTLByte(ptl)
	rbsp[offset+11] = byte(ptl.levelIDC)
	rbsp[offset+12] = 0x80 // one byte of syntax past the PTL
	return escapeRBSP(rbsp)
}

// hevcTestNAL builds a VPS/SPS NAL with a base-layer header and a PTL at the
// spec offset, escaped like a real record.
func hevcTestNAL(nalType byte, ptl hevcPTL) []byte {
	return hevcTestNALWithHeader(nalType, ptl, nalType<<1, 0x01)
}

// escapeRBSP is the inverse of unescapeRBSP for test fixtures.
func escapeRBSP(b []byte) []byte {
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c <= 3 {
			out = append(out, 3)
			zeros = 0
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

type hvcCTestArray struct {
	nalType byte
	nalus   [][]byte
}

func hvcCTestRecord(header, level byte, arrays ...hvcCTestArray) []byte {
	record := make([]byte, 23)
	record[0] = 1
	record[1] = header
	record[12] = level
	record[22] = byte(len(arrays))
	for _, array := range arrays {
		record = append(record, 0x80|array.nalType)
		record = binary.BigEndian.AppendUint16(record, uint16(len(array.nalus)))
		for _, nal := range array.nalus {
			record = binary.BigEndian.AppendUint16(record, uint16(len(nal)))
			record = append(record, nal...)
		}
	}
	return record
}

func hevcTestConfig(header, vps, sps hevcPTL) []byte {
	return hvcCTestRecord(hevcPTLByte(header), byte(header.levelIDC),
		hvcCTestArray{32, [][]byte{hevcTestNAL(32, vps)}},
		hvcCTestArray{33, [][]byte{hevcTestNAL(33, sps)}},
	)
}

// TestHvcCUnderreportsTier pins the single confirmed defect and the shapes that
// must not be treated as one.
func TestHvcCUnderreportsTier(t *testing.T) {
	main := hevcPTL{profileIDC: 1, levelIDC: 93}
	high := hevcPTL{profileIDC: 1, levelIDC: 93, highTier: true}
	high10 := hevcPTL{profileIDC: 2, levelIDC: 93, highTier: true}
	highOtherLevel := hevcPTL{profileIDC: 1, levelIDC: 120, highTier: true}

	cases := []struct {
		name string
		rec  []byte
		want bool
	}{
		{"main everywhere", hevcTestConfig(main, main, main), false},
		{"high everywhere is consistent", hevcTestConfig(high, high, high), false},
		{"header main, parameters high", hevcTestConfig(main, high, high), true},
		{"header high, parameters main is upper capability", hevcTestConfig(high, main, main), false},
		{"header main, one parameter high", hevcTestConfig(main, high, main), false},
		{"profile mismatch", hevcTestConfig(main, high10, high10), false},
		{"level mismatch", hevcTestConfig(main, highOtherLevel, highOtherLevel), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, ok := parseHvcC(tc.rec)
			if !ok {
				t.Fatal("record rejected")
			}
			if got := hvcCUnderreportsTier(cfg); got != tc.want {
				t.Fatalf("hvcCUnderreportsTier = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestParseHvcCRejectsMalformed proves doubt is never a positive detection.
func TestParseHvcCRejectsMalformed(t *testing.T) {
	main := hevcPTL{profileIDC: 1, levelIDC: 93}
	high := hevcPTL{profileIDC: 1, levelIDC: 93, highTier: true}
	valid := hevcTestConfig(main, high, high)

	badVersion := append([]byte(nil), valid...)
	badVersion[0] = 2
	truncated := valid[:22]
	noArrays := append([]byte(nil), valid...)
	noArrays[22] = 0
	tooManyArrays := append([]byte(nil), valid...)
	tooManyArrays[22] = maxHvcCArrays + 1
	noVPS := hvcCTestRecord(hevcPTLByte(main), 93, hvcCTestArray{33, [][]byte{hevcTestNAL(33, high)}})
	wrongNALType := hvcCTestRecord(hevcPTLByte(main), 93,
		hvcCTestArray{32, [][]byte{hevcTestNAL(33, high)}},
		hvcCTestArray{33, [][]byte{hevcTestNAL(33, high)}})
	nonBaseLayer := hvcCTestRecord(hevcPTLByte(main), 93,
		hvcCTestArray{32, [][]byte{hevcTestNALWithHeader(32, high, 32<<1|1, 0x01)}},
		hvcCTestArray{33, [][]byte{hevcTestNAL(33, high)}})
	zeroTemporalID := hvcCTestRecord(hevcPTLByte(main), 93,
		hvcCTestArray{32, [][]byte{hevcTestNALWithHeader(32, high, 32<<1, 0)}},
		hvcCTestArray{33, [][]byte{hevcTestNAL(33, high)}})
	forbiddenBit := hvcCTestRecord(hevcPTLByte(main), 93,
		hvcCTestArray{32, [][]byte{hevcTestNALWithHeader(32, high, 0x80|32<<1, 0x01)}},
		hvcCTestArray{33, [][]byte{hevcTestNAL(33, high)}})

	pastEnd := make([]byte, 23)
	pastEnd[0] = 1
	pastEnd[1] = hevcPTLByte(main)
	pastEnd[12] = 93
	pastEnd[22] = 1
	pastEnd = append(pastEnd, 0x80|32, 0, 1) // one array, one NAL
	pastEnd = append(pastEnd, 0, 0xff)       // length 255 with no bytes

	tooManyNALs := make([]byte, 23)
	tooManyNALs[0] = 1
	tooManyNALs[1] = hevcPTLByte(main)
	tooManyNALs[12] = 93
	tooManyNALs[22] = 1
	tooManyNALs = append(tooManyNALs, 0x80|32, 0, maxHvcCNalus+1)

	duplicateVPS := hvcCTestRecord(hevcPTLByte(main), 93,
		hvcCTestArray{32, [][]byte{hevcTestNAL(32, high), hevcTestNAL(32, high)}},
		hvcCTestArray{33, [][]byte{hevcTestNAL(33, high)}})
	duplicateSPS := hvcCTestRecord(hevcPTLByte(main), 93,
		hvcCTestArray{32, [][]byte{hevcTestNAL(32, high)}},
		hvcCTestArray{33, [][]byte{hevcTestNAL(33, high), hevcTestNAL(33, high)}})
	badEscape := hvcCTestRecord(hevcPTLByte(main), 93,
		hvcCTestArray{32, [][]byte{{32 << 1, 0x01, 0x0c, 0x01, 0x00, 0x00, 0x03, 0xff, 0x00, 0x00}}},
		hvcCTestArray{33, [][]byte{hevcTestNAL(33, high)}})

	shortVPS := make([]byte, 18) // header + PTL only, no trailing syntax
	shortVPS[0] = 32 << 1
	shortVPS[1] = 0x01
	shortVPS[2] = 0x0c
	shortVPS[3] = 0x01
	shortVPS[4] = 0xff
	shortVPS[5] = 0xff
	shortVPS[6] = hevcPTLByte(high)
	shortVPS[17] = 93
	shortVPSRecord := hvcCTestRecord(hevcPTLByte(main), 93,
		hvcCTestArray{32, [][]byte{shortVPS}},
		hvcCTestArray{33, [][]byte{hevcTestNAL(33, high)}})

	multiLayerVPS := make([]byte, 19)
	multiLayerVPS[0] = 32 << 1
	multiLayerVPS[1] = 0x01
	multiLayerVPS[2] = 0x0d // vps_max_layers_minus1 high bits = 1
	multiLayerVPS[3] = 0x01
	multiLayerVPS[4] = 0xff
	multiLayerVPS[5] = 0xff
	multiLayerVPS[6] = hevcPTLByte(high)
	multiLayerVPS[17] = 93
	multiLayerVPSRecord := hvcCTestRecord(hevcPTLByte(main), 93,
		hvcCTestArray{32, [][]byte{multiLayerVPS}},
		hvcCTestArray{33, [][]byte{hevcTestNAL(33, high)}})

	cases := map[string][]byte{
		"version":             badVersion,
		"truncated record":    truncated,
		"no arrays":           noArrays,
		"too many arrays":     tooManyArrays,
		"missing VPS":         noVPS,
		"wrong NAL type":      wrongNALType,
		"non-base layer":      nonBaseLayer,
		"zero temporal id":    zeroTemporalID,
		"forbidden bit":       forbiddenBit,
		"NAL length past end": pastEnd,
		"too many NALs":       tooManyNALs,
		"duplicate VPS":       duplicateVPS,
		"duplicate SPS":       duplicateSPS,
		"invalid escape":      badEscape,
		"VPS ends at PTL":     shortVPSRecord,
		"multi-layer VPS":     multiLayerVPSRecord,
	}
	for name, rec := range cases {
		if _, ok := parseHvcC(rec); ok {
			t.Fatalf("%s: malformed record accepted", name)
		}
	}
}
