package commands

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/download"
)

func TestAudioDownloadRejectsUnknownHostBeforeExec(t *testing.T) {
	for _, command := range []string{"play", "ytmp3", "playvn"} {
		for _, raw := range []string{"https://attacker.example/audio", "https://youtube.com.attacker.example/audio", "https://open.spotify.com/track/fixture"} {
			t.Run(command+"/"+raw, func(t *testing.T) {
				exec := &fakeDownloadExec{}
				media := &docMedia{fakeMedia: &fakeMedia{}}
				d := newDownloadDeps(t, media)
				d.DownloadExec = exec
				err := d.downloadAndSend(context.Background(), "chat", "quote", raw, planForCommand(command))
				if !errors.Is(err, download.ErrNoResolver) {
					t.Fatalf("error = %v, want ErrNoResolver before subprocess", err)
				}
				if len(exec.calls) != 0 || len(media.audios) != 0 || len(media.docs) != 0 {
					t.Fatal("unapproved host reached the subprocess or send boundary")
				}
				entries, err := os.ReadDir(d.TempDir)
				if err != nil || len(entries) != 0 {
					t.Fatalf("unexpected download staging: entries=%v err=%v", entries, err)
				}
			})
		}
	}
}
