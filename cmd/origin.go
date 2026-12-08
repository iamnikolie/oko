package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-rod/rod/lib/proto"
)

// originOf reduces a URL to what the browser treats as one site: scheme, host
// and port. Local files count as one origin; about:, data: and the like are
// their own origin per URL (minus the fragment).
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return raw
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "ws", "wss", "ftp":
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "ws": "80", "https": "443", "wss": "443", "ftp": "21"}[scheme]
		}
		return scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port
	case "file":
		return "file://"
	}
	u.Fragment = ""
	return u.String()
}

// seenPath is where this session's per-tab "last seen URL" lives: per profile,
// one file per session key.
func (s *session) seenPath() string {
	h := sha256.Sum256([]byte(s.me.Key))
	return filepath.Join(s.prof.Dir, "seen", hex.EncodeToString(h[:8])+".json")
}

// seenURLs loads the URLs this session last saw per tab, dropping closed tabs.
func (s *session) seenURLs() map[string]string {
	if s.seen != nil {
		return s.seen
	}
	s.seen = map[string]string{}
	if b, err := os.ReadFile(s.seenPath()); err == nil {
		_ = json.Unmarshal(b, &s.seen)
	}
	return s.seen
}

func (s *session) saveSeen() {
	if s.seen == nil {
		return
	}
	path := s.seenPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	b, _ := json.Marshal(s.seen)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err == nil {
		_ = os.Rename(tmp, path)
	}
}

// pruneSeen forgets tabs that are gone.
func (s *session) pruneSeen(live map[string]bool) {
	for id := range s.seenURLs() {
		if !live[id] {
			delete(s.seen, id)
		}
	}
}

// lastURL is where this session last saw the tab, "" when it never did.
func (s *session) lastURL(id string) string {
	if u := s.seenURLs()[id]; u != "" {
		return u
	}
	if id == s.me.Tab {
		return s.me.URL
	}
	return ""
}

// checkDrift compares the tab's URL with the one this session last saw there.
// Any change prints a note; a change of origin also refuses commands that act
// on the page, unless --force: the caller has not seen the page they would act
// on. Nothing is recorded here, so a refused command is refused again until a
// read-only command (or --force) has looked.
func (s *session) checkDrift(t *proto.TargetTargetInfo) error {
	id := string(t.TargetID)
	was := s.lastURL(id)
	if was != "" && t.URL != was {
		if s.writes && !forceFlag && originOf(was) != originOf(t.URL) {
			return fmt.Errorf("tab %s is on another origin since your last command (was %s, now %s): "+
				"look first with 'oko snap' or 'oko read', or pass --force",
				shortID(t.TargetID), originOf(was), originOf(t.URL))
		}
		fmt.Fprintf(stderr, "oko: note: tab %s navigated since your last command (was %s, now %s)\n", shortID(t.TargetID), was, t.URL)
		if id == s.me.Tab {
			s.me.URL = t.URL
		}
	}
	s.seenTab = t.TargetID
	return nil
}
