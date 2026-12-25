package panel

import (
	"context"
	"net/http"

	"github.com/imlangley/rhinzero-go/internal/commands"
	"github.com/imlangley/rhinzero-go/internal/dispatch"
	"github.com/imlangley/rhinzero-go/internal/health"
	"github.com/imlangley/rhinzero-go/internal/toolsupdate"
)

// Runtime is everything that only exists once the bot is wired. The panel
// answers "still starting" for the parts that need it until Attach.
type Runtime struct {
	Deps       *commands.Deps
	Dispatcher *dispatch.Dispatcher
	// Lanes reports the inbound lanes; nil without WhatsApp.
	Lanes func() []health.QueueStatus
	// Send sends one message as the bot; nil without WhatsApp.
	Send func(ctx context.Context, m ChatSend) error
	// Older asks the main phone for messages before the given one. They
	// arrive later through HeardOlder; nil without WhatsApp.
	Older func(ctx context.Context, chat string, before ChatMessage) error
	// Tools reads and updates the downloader programs.
	Tools Tools
}

// Tools is the downloader updater.
type Tools interface {
	Version(ctx context.Context, name string) (string, error)
	Update(ctx context.Context, name string) (toolsupdate.Result, error)
}

// Attach hands the wired bot to the panel.
func (s *Server) Attach(rt Runtime) { s.runtime.Store(&rt) }

func (s *Server) routes() http.Handler {
	open := http.NewServeMux()
	private := http.NewServeMux()
	open.HandleFunc("POST /api/v1/session", s.signIn)
	open.Handle("/api/", s.signedIn(private))
	open.Handle("/", assets())

	private.HandleFunc("GET /api/v1/events", s.stream)
	private.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		s.writeError(w, r, notFound("Alamat ini tidak ada."))
	})
	s.sessionRoutes(private)
	s.overviewRoutes(private)
	s.userRoutes(private)
	s.privateRoutes(private)
	s.settingRoutes(private)
	s.aiRoutes(private)
	s.groupRoutes(private)
	s.contentRoutes(private)
	s.systemRoutes(private)
	s.broadcastRoutes(private)
	s.controlRoutes(private)
	s.healthRoutes(private)
	s.reportRoutes(private)
	s.chatRoutes(private)
	return s.guard(open)
}
