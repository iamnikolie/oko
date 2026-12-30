package bridge

import "sync"

// hub is everything of one paired oko profile: the link to its extension
// (one Chrome profile), the tabs handed over there, and the CDP sessions of
// the oko commands that drive them. Hubs do not share tabs or sessions.
type hub struct {
	name string

	mu        sync.Mutex
	ext       *extConn
	tabs      map[int]*Tab
	allowNew  bool
	version   string
	extBuild  string
	tabsSeen  bool // the connected extension has reported its tabs
	product   string
	userAgent string
	clients   map[*cdpClient]bool
	sessions  map[string]*vsession // virtual session id → session
	children  map[string]int       // child session id (frames, workers) → tab id
	frames    map[string]frameRef  // child target id → where it hangs
	nextSess  int
	// ending counts the sessions being cleaned up per tab: a new session on
	// the tab waits for them, or their late Page.disable would hit it.
	ending map[int]int
	// gone: tabs that left the list lately, newest last, so a command naming
	// one hears why instead of "No target with given id found".
	gone []GoneTab
}

// maxGone is how many tabs that left the list the hub remembers.
const maxGone = 32

// GoneTab is a tab that is no longer handed to oko, and why in plain words.
type GoneTab struct {
	TargetID string `json:"targetId"`
	Reason   string `json:"reason"`
}

// forgetLocked records that target id left the list for reason. Callers hold mu.
func (s *hub) forgetLocked(id, reason string) {
	for i, g := range s.gone {
		if g.TargetID == id {
			s.gone = append(s.gone[:i], s.gone[i+1:]...)
			break
		}
	}
	s.gone = append(s.gone, GoneTab{TargetID: id, Reason: reason})
	if len(s.gone) > maxGone {
		s.gone = s.gone[len(s.gone)-maxGone:]
	}
}

// goneError is the error for a command that names target id, which is not
// (or no longer) a handed-over tab: why it left, when the hub knows.
func (s *hub) goneError(id string) *cdpError {
	if why := s.goneReason(id); why != "" {
		return &cdpError{Code: -32602, Message: "tab " + short(id) + " is no longer handed to oko: " + why}
	}
	return &cdpError{Code: -32602, Message: "No target with given id found"}
}

func (s *hub) goneReason(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, g := range s.gone {
		if g.TargetID == id {
			return g.Reason
		}
	}
	return ""
}

func newHub(name string) *hub {
	return &hub{
		name:     name,
		tabs:     map[int]*Tab{},
		clients:  map[*cdpClient]bool{},
		sessions: map[string]*vsession{},
		ending:   map[int]int{},
		children: map[string]int{},
		frames:   map[string]frameRef{},
	}
}
