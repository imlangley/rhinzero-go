package tools

// time_current_time — v1 TIME_CURRENT_TIME_TOOL + executeCurrentTimeTool
// (webTools.js:366-380, timeContext.js:52-73). Keeps get_time_wib as an
// additive compatibility alias; this tool adds IANA timezones and the v1
// output formats. Invalid explicit zones fail clearly instead of silently
// claiming WIB.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // production hosts may not ship zoneinfo

	"github.com/imlangley/rhinzero-go/internal/ai"
)

const (
	defaultTimeZone = "Asia/Jakarta"
	timeArgsMaxByte = 4 << 10
)

var timeFormatLayouts = map[string]string{
	"YYYY-MM-DD HH:mm:ss": "2006-01-02 15:04:05",
	"YYYY-MM-DD":          "2006-01-02",
	"h:mm A":              "3:04 PM",
}

var indonesianWeekday = map[time.Weekday]string{
	time.Sunday: "Minggu", time.Monday: "Senin", time.Tuesday: "Selasa",
	time.Wednesday: "Rabu", time.Thursday: "Kamis", time.Friday: "Jumat",
	time.Saturday: "Sabtu",
}

func (c *Catalog) now() time.Time {
	if c.opts.Now != nil {
		return c.opts.Now()
	}
	return time.Now()
}

func newTimeCurrentTimeTool(c *Catalog) ai.Tool {
	return webTool{
		catalog: c,
		name:    "time_current_time",
		description: "Get the current date, day, and time. Use before answering questions about now, today, " +
			"tomorrow, weekday, current hour, or when the user corrects your date/time. " +
			"Default timezone is Asia/Jakarta (WIB).",
		parameters: json.RawMessage(`{"type":"object","properties":{
			"timezone":{"type":"string","description":"IANA timezone. Default Asia/Jakarta for WIB."},
			"format":{"type":"string","enum":["YYYY-MM-DD HH:mm:ss","YYYY-MM-DD","h:mm A"],"description":"Output format. Omit for the readable default with weekday and zone; an explicit format is returned exactly with no weekday/zone suffix."}
		}}`),
		run: func(ctx context.Context, c *Catalog, _ ai.ToolContext, rawArgs json.RawMessage) (string, error) {
			if len(rawArgs) > timeArgsMaxByte {
				return "", fmt.Errorf("invalid arguments: too large")
			}
			if err := ctx.Err(); err != nil {
				return "", fmt.Errorf("tools: %w", err)
			}
			var args struct {
				Timezone string `json:"timezone"`
				Format   string `json:"format"`
			}
			if len(rawArgs) > 0 {
				if err := json.Unmarshal(rawArgs, &args); err != nil {
					return "", fmt.Errorf("invalid arguments")
				}
			}
			zone := strings.TrimSpace(args.Timezone)
			if zone == "" {
				zone = defaultTimeZone
			}
			loc, err := time.LoadLocation(zone)
			if err != nil {
				return "", fmt.Errorf("invalid timezone %q", zone)
			}
			now := c.now().In(loc)
			format := strings.TrimSpace(args.Format)
			if format != "" {
				if layout, ok := timeFormatLayouts[format]; ok {
					// An explicit format is returned exactly, with no weekday
					// or zone suffix appended.
					return now.Format(layout), nil
				}
			}
			// Omitted (or unknown) format keeps the readable default that
			// carries the Indonesian weekday and the resolved zone.
			return now.Format("2006-01-02 15:04:05") +
				" (" + indonesianWeekday[now.Weekday()] + ", " + loc.String() + ")", nil
		},
	}
}
