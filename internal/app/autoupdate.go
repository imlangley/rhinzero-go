package app

import (
	"log/slog"
	"time"

	"github.com/imlangley/rhinzero-go/internal/config"
	"github.com/imlangley/rhinzero-go/internal/toolsupdate"
)

// maxInitialSeconds caps a first-check delay so a huge env value cannot overflow
// time.Duration when multiplied by time.Second.
const maxInitialSeconds = 30 * 24 * 3600

// initialDelay converts env seconds to a duration. Any negative value collapses
// to a short negative sentinel so scheduleDelays applies the tool default (a
// huge negative must not overflow the multiply and turn positive). A huge
// positive is clamped so it cannot overflow either.
func initialDelay(sec int) time.Duration {
	if sec < 0 {
		return -time.Second
	}
	if sec > maxInitialSeconds {
		sec = maxInitialSeconds
	}
	return time.Duration(sec) * time.Second
}

// newToolUpdater builds the downloader auto-updater from env. It returns nil
// when every auto-update is off, so Boot skips start and Shutdown skips stop.
func newToolUpdater(env config.Env, logger *slog.Logger) *toolsupdate.Updater {
	var schedules []toolsupdate.Schedule
	if env.YTDLPAutoUpdate {
		schedules = append(schedules, toolsupdate.Schedule{
			Tool:    toolsupdate.ToolYTDLP,
			Hours:   env.YTDLPAutoUpdateHours,
			Initial: initialDelay(env.YTDLPAutoUpdateInitialSeconds),
		})
	}
	if env.GalleryDLAutoUpdate {
		schedules = append(schedules, toolsupdate.Schedule{
			Tool:    toolsupdate.ToolGalleryDL,
			Hours:   env.GalleryDLAutoUpdateHours,
			Initial: initialDelay(env.GalleryDLAutoUpdateInitialSeconds),
		})
	}
	if len(schedules) == 0 {
		return nil
	}
	return toolsupdate.New(toolsupdate.Options{
		BinDir:          env.ToolBinDir,
		Logger:          logger,
		Schedules:       schedules,
		GalleryDLBinary: env.GalleryDLBinary,
	})
}
