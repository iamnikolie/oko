package cmd

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/go-rod/rod/lib/proto"
)

// defaultMaxWindows is how many windows one agent session may keep on the
// user's screen, over all the --session names it uses.
const defaultMaxWindows = 3

// maxWindows is the limit for a profile, 0 for none. Without a window on the
// screen there is none, unless $OKO_MAX_WINDOWS asks for one.
func (s *session) maxWindows() int {
	if n, err := strconv.Atoi(os.Getenv("OKO_MAX_WINDOWS")); err == nil && n >= 0 {
		return n
	}
	if s.prof.State.Headless {
		return 0
	}
	return defaultMaxWindows
}

// checkWindows refuses one more lasting window when this agent session already
// has its share. Parallel jobs under invented session names once covered the
// user's desktop; a warning would scroll by in exactly that script. Headless
// profiles, the user's own Chrome (its tabs share one window) and a person in a
// terminal are not limited. The caller holds the tab lock.
func (s *session) checkWindows() error {
	agent, limit := agentSessionKey(), s.maxWindows()
	if limit == 0 || agent == "default" || s.prof.State.Extension || qaActive != nil {
		return nil
	}
	ts, err := s.tabs()
	if err != nil {
		return err
	}
	mine := map[string]bool{}
	for _, id := range s.me.Opened {
		mine[id] = true
	}
	for _, k := range append(s.prof.Children(agent), agent) {
		for _, id := range s.prof.Session(k).Opened {
			mine[id] = true
		}
	}
	var open []string
	for _, t := range ts {
		if mine[string(t.TargetID)] {
			open = append(open, shortID(t.TargetID))
		}
	}
	if len(open) < limit {
		return nil
	}
	return fmt.Errorf("this agent already has %d windows on the user's screen (%s), the most it may have. "+
		"Reuse one ('oko open <url>' without --new, in the session that owns it) or close it ('oko close <id> --force'). "+
		"Without any window: 'oko shot <url>... --widths 1440,390' for screenshots, 'oko read <url>...' for text, "+
		"'oko -p <name> up --headless' for anything else", len(open), strings.Join(open, ", "))
}

// underAgent ties a named session to the agent session it runs under.
func (s *session) underAgent() {
	if k := agentSessionKey(); s.me.Parent == "" && k != "default" && k != s.me.Key {
		s.me.Parent = k
	}
}

// claimWindow takes a tab that is already there as this session's window.
func (s *session) claimWindow(id proto.TargetTargetID) error {
	s.underAgent()
	s.setCurrent(id)
	return s.me.Save()
}
