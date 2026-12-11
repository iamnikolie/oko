package cmd

import (
	"time"

	"github.com/go-rod/rod/lib/proto"

	"github.com/iamnikolie/oko/internal/chrome"
)

// newTargetWindow is where oko opens a tab of its own. In a browser oko
// launched it gets its own background window: alone there it stays the
// window's visible tab, so screenshots and human input never need to
// activate it, which on macOS raises Chrome over whatever the user is doing.
// A handed-over Chrome (extension) is the user's own: tabs go where they did.
func (s *session) newTargetWindow() bool {
	return !s.prof.State.Extension
}

// activateQuietly makes a hidden tab the visible one, then hands the
// foreground back to the app the user was in: activating a target raises
// Chrome on macOS, and oko must not pull the user out of their work.
func (s *session) activateQuietly(id proto.TargetTargetID) {
	front := 0
	if !s.prof.State.Headless {
		front = chrome.FrontmostPID()
	}
	_ = proto.TargetActivateTarget{TargetID: id}.Call(s.b)
	if front == 0 {
		return
	}
	// Chrome raises its window asynchronously; watch briefly and undo it.
	for i := 0; i < 10; i++ {
		now := chrome.FrontmostPID()
		if now != 0 && now != front {
			chrome.Refocus(front)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
