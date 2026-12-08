// Command chatlog prints a read-only, sanitized view of the private bot
// interaction diagnostics directory. It never boots the app, reads
// env/config/session state, migrates a database or contacts the network; it only
// reads the diagnostics directory given by --dir.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/imlangley/rhinzero-go/internal/diagnostics"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "chatlog:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("chatlog", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", "", "diagnostics directory (required)")
	since := fs.String("since", "", "start time RFC3339 (inclusive)")
	until := fs.String("until", "", "end time RFC3339 (inclusive)")
	chat := fs.String("chat", "", "hashed chat id filter")
	sender := fs.String("sender", "", "hashed sender id filter")
	limit := fs.Int("limit", diagnostics.DefaultLimit, "max events, most recent kept")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*dir) == "" {
		return errors.New("-dir is required")
	}
	abs, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		return fmt.Errorf("dir: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("dir: refusing symlink %s", abs)
	}
	if !fi.IsDir() {
		return fmt.Errorf("dir: not a directory %s", abs)
	}

	q := diagnostics.Query{Chat: *chat, Sender: *sender, Limit: *limit}
	if *since != "" {
		t, err := time.Parse(time.RFC3339, *since)
		if err != nil {
			return fmt.Errorf("-since: %w", err)
		}
		q.Since = t
	}
	if *until != "" {
		t, err := time.Parse(time.RFC3339, *until)
		if err != nil {
			return fmt.Errorf("-until: %w", err)
		}
		q.Until = t
	}
	if !q.Since.IsZero() && !q.Until.IsZero() && q.Since.After(q.Until) {
		return errors.New("-since is after -until")
	}

	res, err := diagnostics.Read(context.Background(), abs, q)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	for _, ev := range res.Events {
		if err := enc.Encode(ev); err != nil {
			return err
		}
	}

	cov := res.Coverage
	fmt.Fprintf(stderr, "coverage: segments=%d bytes=%d cap=%d ttl=%s valid=%d retained=%d matching=%d returned=%d limited=%v truncated=%d partial_tail=%v at_cap=%v\n",
		cov.Segments, cov.TotalBytes, cov.CapBytes, cov.TTL, cov.Valid, cov.Retained, cov.Matching, cov.Returned, cov.Limited, cov.Truncated, cov.PartialTail, cov.AtCap)
	if !cov.From.IsZero() {
		fmt.Fprintf(stderr, "range: %s .. %s\n", cov.From.Format(time.RFC3339), cov.To.Format(time.RFC3339))
	}
	for _, g := range cov.Gaps {
		fmt.Fprintf(stderr, "gap: %s\n", g)
	}
	return nil
}
