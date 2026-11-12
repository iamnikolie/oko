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
}

func newHub(name string) *hub {
	return &hub{
		name:     name,
		tabs:     map[int]*Tab{},
		clients:  map[*cdpClient]bool{},
		sessions: map[string]*vsession{},
		children: map[string]int{},
		frames:   map[string]frameRef{},
	}
}
