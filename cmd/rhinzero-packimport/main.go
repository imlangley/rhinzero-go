// rhinzero-packimport imports an existing v1 sticker pool into the opt-in shared
// legacy collection. It is DRY RUN by default: nothing is written unless both
// -apply and -allow-shared-legacy are given.
//
// The source is a STAGING COPY of the v1 pool (index.json, packs.json, files/,
// and an optional legacy-sounds.json). The v1 production directory is never
// read or written by this tool. Stop the service and snapshot the target store
// before -apply; promotion is one rename of a fully written staging directory.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/imlangley/rhinzero-go/internal/media/pack"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("rhinzero-packimport", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var source, target, reportPath string
	var apply, allow bool
	fs.StringVar(&source, "source-dir", "", "v1 pool staging copy (index.json, packs.json, files/)")
	fs.StringVar(&target, "target-dir", "", "pack store directory; required with -apply")
	fs.StringVar(&reportPath, "report", "", "write the JSON report here instead of stdout")
	fs.BoolVar(&apply, "apply", false, "promote the validated collection (default dry run)")
	fs.BoolVar(&allow, "allow-shared-legacy", false, "explicitly allow the shared global legacy collection")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if source == "" {
		fmt.Fprintln(stderr, "rhinzero-packimport: -source-dir is required")
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rep, err := pack.ImportLegacy(ctx, pack.LegacyImportOptions{
		SourceDir:         source,
		TargetDir:         target,
		Apply:             apply,
		AllowSharedLegacy: allow,
	})

	if data, jerr := json.MarshalIndent(rep, "", "  "); jerr == nil {
		data = append(data, '\n')
		switch {
		case reportPath != "":
			f, werr := os.OpenFile(reportPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if werr == nil {
				_, werr = f.Write(data)
				if cerr := f.Close(); werr == nil {
					werr = cerr
				}
			}
			if werr != nil && err == nil {
				err = fmt.Errorf("write report: %w", werr)
			}
		default:
			_, _ = stdout.Write(data)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "rhinzero-packimport: %v\n", err)
		return 1
	}
	return 0
}
