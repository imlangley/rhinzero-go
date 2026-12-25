package panel

import (
	"context"
	"sync"
	"time"

	"github.com/imlangley/rhinzero-go/internal/commands"
)

const (
	groupsFresh = 2 * time.Minute
	groupsBound = 20 * time.Second
)

// groupCache keeps the joined-group list, which costs WhatsApp a request.
type groupCache struct {
	mu   sync.Mutex
	at   time.Time
	list []commands.GroupSummary
	name map[string]string
}

// groupList returns the joined groups. When WhatsApp does not answer, an older
// list is better than none.
func (s *Server) groupList(ctx context.Context) ([]commands.GroupSummary, error) {
	rt := s.runtime.Load()
	if rt == nil {
		return nil, errStarting
	}
	c := &s.groups
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) < groupsFresh {
		return c.list, nil
	}
	if rt.Deps.GroupLister == nil {
		return nil, errOffline
	}
	ctx, cancel := context.WithTimeout(ctx, groupsBound)
	defer cancel()
	list, err := rt.Deps.GroupLister.ListGroups(ctx)
	if err != nil {
		if c.list != nil {
			return c.list, nil
		}
		s.opts.Logger.Warn("panel_group_list_failed", "err", err)
		return nil, errOffline
	}
	names := make(map[string]string, len(list))
	for _, g := range list {
		names[g.JID] = g.Subject
	}
	c.list, c.name, c.at = list, names, time.Now()
	return list, nil
}

// groupName is the last known name of a group, or "".
func (s *Server) groupName(jid string) string {
	s.groups.mu.Lock()
	defer s.groups.mu.Unlock()
	return s.groups.name[jid]
}

func (s *Server) forgetGroups() {
	s.groups.mu.Lock()
	defer s.groups.mu.Unlock()
	s.groups.at = time.Time{}
}
