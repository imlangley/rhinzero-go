package download

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/imlangley/rhinzero-go/internal/observability"
)

func TestSanitizeSubprocessStderr(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		want   []string
		absent []string
	}{
		{
			name:   "known yt-dlp import failure",
			in:     "ERROR: Cannot import yt-dlp or youtube-dl",
			want:   []string{"Cannot import yt-dlp or youtube-dl"},
			absent: nil,
		},
		{
			name:   "socks proxy credentials",
			in:     "proxy socks5://user:pass@10.9.8.7:1080 refused",
			want:   []string{"proxy", redactedURL},
			absent: []string{"user", "pass", "10.9.8.7", "socks5"},
		},
		{
			name:   "header credentials",
			in:     "Cookie: SID=abc123\nSet-Cookie: csrftoken=zzz\nAuthorization: Bearer tok123",
			want:   []string{"Cookie: " + observability.Redacted, "Authorization: "},
			absent: []string{"abc123", "zzz", "tok123", "Bearer"},
		},
		{
			name:   "query credentials",
			in:     "GET https://x.test/a?access_token=tok123&api_key=k1",
			want:   []string{"GET "},
			absent: []string{"tok123", "k1", "x.test"},
		},
		{
			name:   "labeled credentials",
			in:     "api_key: k1 password=hunter2",
			want:   []string{"api_key=[REDACTED]", "password=[REDACTED]"},
			absent: []string{"k1", "hunter2"},
		},
		{
			name:   "private paths",
			in:     `open C:\Users\operator\secrets\cookies.txt and /home/operator/.cookies/jar.txt: denied`,
			want:   []string{"open", "and", "denied"},
			absent: []string{"operator", "cookies.txt", "jar.txt", "Users"},
		},
		{
			name:   "terminal controls",
			in:     "\x1b[31mERROR\x1b[0m: boom\x07\r\nnext",
			want:   []string{"ERROR: boom next"},
			absent: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeSubprocessStderr(tc.in)
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("sanitized %q missing %q", got, want)
				}
			}
			for _, leak := range tc.absent {
				if strings.Contains(got, leak) {
					t.Errorf("sanitized %q leaked %q", got, leak)
				}
			}
			for _, r := range got {
				if r < 0x20 || r == 0x7f {
					t.Errorf("sanitized output still has control rune %q", r)
				}
			}
		})
	}
}

func TestSanitizeSubprocessStderrIsBounded(t *testing.T) {
	got := sanitizeSubprocessStderr("start " + strings.Repeat("word ", 400) + "final error")
	if len(got) > maxSubprocessDiagnostic {
		t.Fatalf("summary length = %d, max = %d", len(got), maxSubprocessDiagnostic)
	}
	if !strings.HasPrefix(got, truncatedTag) {
		t.Fatalf("long summary missing truncation marker: %q", got[:20])
	}
	if !strings.HasSuffix(got, "final error") {
		t.Fatalf("truncation dropped the final error: %q", got)
	}
}

type fakeExitCode int

func (e fakeExitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e fakeExitCode) ExitCode() int { return int(e) }

func TestSubprocessDiagnosticPreservesCauseAndExit(t *testing.T) {
	base := fmt.Errorf("%w: %w", ErrSubprocessFailed, fakeExitCode(4))
	err := withSubprocessDiagnostic(base, "ERROR: Cookie: SID=leak")
	if !errors.Is(err, ErrSubprocessFailed) {
		t.Fatalf("cause lost: %v", err)
	}
	if !strings.Contains(err.Error(), "Cookie: [REDACTED]") || strings.Contains(err.Error(), "leak") {
		t.Fatalf("error text is not the sanitized summary: %v", err)
	}
	if got := SubprocessSummary(err); !strings.Contains(got, "Cookie: [REDACTED]") {
		t.Fatalf("summary = %q", got)
	}
	code, ok := SubprocessExitCode(err)
	if !ok || code != 4 {
		t.Fatalf("exit = %d, %v; want 4, true", code, ok)
	}
	if _, ok := SubprocessExitCode(errors.New("no exit here")); ok {
		t.Fatal("fabricated an exit code for a non-exit failure")
	}
}

func TestRunnersAttachSanitizedDiagnostic(t *testing.T) {
	stderr := "ERROR: Cannot import yt-dlp or youtube-dl socks5://user:pass@10.0.0.1:1080 /home/operator/jar.txt"
	cases := []struct {
		name string
		run  func(context.Context, ExecRunner, string, string) error
	}{
		{"yt-dlp", func(ctx context.Context, exec ExecRunner, input, dir string) error {
			_, err := (YTDLPRunner{}).Run(ctx, exec, input, dir, YTDLPOptions{})
			return err
		}},
		{"gallery-dl", func(ctx context.Context, exec ExecRunner, input, dir string) error {
			_, err := (GalleryDLRunner{}).Run(ctx, exec, input, dir, GalleryDLOptions{})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fe := &fakeExec{stderr: stderr, err: fmt.Errorf("download: subprocess failed: exit status 4")}
			err := tc.run(context.Background(), fe, "https://pin.it/fixture", t.TempDir())
			if !errors.Is(err, ErrSubprocessFailed) {
				t.Fatalf("err = %v, want ErrSubprocessFailed", err)
			}
			summary := SubprocessSummary(err)
			if !strings.Contains(summary, "Cannot import yt-dlp or youtube-dl") {
				t.Fatalf("summary = %q", summary)
			}
			for _, leak := range []string{"user", "pass", "10.0.0.1", "operator", "jar.txt"} {
				if strings.Contains(summary, leak) {
					t.Errorf("summary leaked %q: %q", leak, summary)
				}
			}
		})
	}
}
