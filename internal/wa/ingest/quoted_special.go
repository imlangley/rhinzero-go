package ingest

import (
	"fmt"
	"math"
	"strings"

	"go.mau.fi/whatsmeow/proto/waE2E"
)

// Quoted special-content bounds (v1 describeQuotedSpecialContent).
const (
	quotedSpecialNameMax   = 120
	quotedSpecialOptionMax = 80
	quotedSpecialPollOpts  = 12
)

// DescribeQuotedSpecialContent returns a bounded, media-free summary of a
// quoted poll/contact/location bubble whose text is empty. It mirrors v1
// helpers/interactive.js describeQuotedSpecialContent: polls keep their name
// plus at most 12 option labels, contacts only a display name or count (never
// the vcard phone), and locations a label plus coordinates only when the
// protobuf actually carries finite, in-range values. Empty means none of these.
func DescribeQuotedSpecialContent(raw *waE2E.Message) string {
	if raw == nil {
		return ""
	}
	// Bounded wrapper unwrap; UnwrapMessage caps its own depth.
	leaf, _ := UnwrapMessage(raw)
	if leaf == nil {
		return ""
	}
	// Poll V4 is a FutureProofMessage wrapper; V1/V2/V3/V5/V6 are direct.
	if p := leaf.GetPollCreationMessageV4().GetMessage(); p != nil {
		leaf = p
	}
	for _, poll := range []*waE2E.PollCreationMessage{
		leaf.GetPollCreationMessage(),
		leaf.GetPollCreationMessageV2(),
		leaf.GetPollCreationMessageV3(),
		leaf.GetPollCreationMessageV5(),
		leaf.GetPollCreationMessageV6(),
	} {
		if poll != nil {
			return describePoll(poll)
		}
	}
	if c := leaf.GetContactMessage(); c != nil {
		return describeContact(c.GetDisplayName(), 0, false)
	}
	if cs := leaf.GetContactsArrayMessage(); cs != nil {
		return describeContact(cs.GetDisplayName(), len(cs.GetContacts()), true)
	}
	if loc := leaf.GetLocationMessage(); loc != nil {
		return describeLocation("lokasi", loc.GetName(), loc.GetAddress(),
			loc.DegreesLatitude, loc.DegreesLongitude)
	}
	if live := leaf.GetLiveLocationMessage(); live != nil {
		return describeLocation("lokasi-live", "", live.GetCaption(),
			live.DegreesLatitude, live.DegreesLongitude)
	}
	return ""
}

func describePoll(poll *waE2E.PollCreationMessage) string {
	name := truncateRunes(strings.TrimSpace(poll.GetName()), quotedSpecialNameMax)
	options := make([]string, 0, quotedSpecialPollOpts)
	for _, opt := range poll.GetOptions() {
		if len(options) == quotedSpecialPollOpts {
			break
		}
		if label := truncateRunes(strings.TrimSpace(opt.GetOptionName()), quotedSpecialOptionMax); label != "" {
			options = append(options, label)
		}
	}
	if len(options) == 0 {
		return fmt.Sprintf("[poll: %s]", name)
	}
	return fmt.Sprintf("[poll: %s - %s]", name, strings.Join(options, " / "))
}

// describeContact renders only the display name, or the array size when the
// array has no name. The vcard is deliberately never read (phone privacy).
func describeContact(displayName string, count int, isArray bool) string {
	if name := truncateRunes(strings.TrimSpace(displayName), quotedSpecialNameMax); name != "" {
		return fmt.Sprintf("[kontak: %s]", name)
	}
	if isArray {
		return fmt.Sprintf("[kontak: %d orang]", count)
	}
	return "[kontak]"
}

// describeLocation emits coordinates only when both values are present, finite
// and in range; a missing/NaN/out-of-range side is never replaced with 0.
func describeLocation(kind, name, address string, lat, lng *float64) string {
	label := truncateRunes(strings.TrimSpace(name), quotedSpecialNameMax)
	if label == "" {
		label = truncateRunes(strings.TrimSpace(address), quotedSpecialNameMax)
	}
	coords := ""
	if lat != nil && lng != nil && validLat(*lat) && validLng(*lng) {
		coords = fmt.Sprintf(" (%.4f,%.4f)", *lat, *lng)
	}
	if label == "" {
		return fmt.Sprintf("[%s%s]", kind, coords)
	}
	return fmt.Sprintf("[%s: %s%s]", kind, label, coords)
}

func validLat(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= -90 && v <= 90 }
func validLng(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= -180 && v <= 180 }

func truncateRunes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
