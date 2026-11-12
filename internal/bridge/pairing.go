package bridge

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	// codeTTL is how long a pairing code printed by 'oko ext pair' works.
	codeTTL = 10 * time.Minute
	// codeAttempts pairing handshakes burn the code, whatever their outcome.
	codeAttempts = 5
	// codeAlphabet has no 0/O, 1/I/L: the code is read off a terminal.
	codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	codeLen      = 8
)

// extOriginRe is a Chrome extension origin: 32 letters a-p.
var extOriginRe = regexp.MustCompile(`^chrome-extension://[a-p]{32}$`)

// installRe is an extension install id: random, made by the extension in
// each Chrome profile it runs in. An unpacked extension has the same origin
// in every profile it is loaded into; the install id tells them apart.
var installRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// nameRe is an oko profile name a pairing is for.
var nameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// DefaultName is the oko profile a pairing is for when none is named
// ('oko ext pair' without -p) and what a pairing from before profiles became.
const DefaultName = "mine"

var (
	errNoCode      = errors.New("no pairing code is open; run 'oko ext pair' and use the code it prints")
	errCodeExpired = errors.New("pairing code expired; run 'oko ext pair' again")
	errCodeWrong   = errors.New("wrong pairing code")
	errCodeBurned  = errors.New("too many pairing attempts; run 'oko ext pair' again")
	errBadOrigin   = errors.New("pairing is only accepted from a Chrome extension")
)

// Pairing holds the one-time code and the paired extensions: one per oko
// profile, each an extension install (a Chrome profile) with the link key
// both sides derived during pairing. The keys sit in a 0600 file and in each
// extension's storage; they never cross the socket.
type Pairing struct {
	path string
	now  func() time.Time

	mu       sync.Mutex
	code     string
	codeName string // the oko profile the open code pairs
	codeExp  time.Time
	attempts int
	saved    []Paired
}

// Paired is one paired extension install.
type Paired struct {
	// Name is the oko profile that drives it (oko -p <name>).
	Name string `json:"name"`
	// Install is the extension's install id; "" for a pairing made before
	// install ids, until that extension first connects with one.
	Install  string    `json:"install"`
	Key      string    `json:"key"`
	Origin   string    `json:"origin"`
	PairedAt time.Time `json:"paired_at"`
}

type pairedFile struct {
	Pairings []Paired `json:"pairings"`
}

// LoadPairing reads the pairing state from path (missing means unpaired). A
// file from before profiles (one key, one origin) becomes the pairing of
// DefaultName; one from before mutual authentication counts as unpaired.
func LoadPairing(path string) *Pairing {
	p := &Pairing{path: path, now: time.Now}
	b, err := os.ReadFile(path)
	if err != nil {
		return p
	}
	var f pairedFile
	_ = json.Unmarshal(b, &f)
	if f.Pairings == nil {
		var old Paired
		if json.Unmarshal(b, &old) == nil && old.Key != "" {
			old.Name, old.Install = DefaultName, ""
			f.Pairings = []Paired{old}
		}
	}
	for _, e := range f.Pairings {
		if k, err := hex.DecodeString(e.Key); err == nil && len(k) == 32 && nameRe.MatchString(e.Name) &&
			(e.Install == "" || installRe.MatchString(e.Install)) {
			p.saved = append(p.saved, e)
		}
	}
	return p
}

// NewCode opens a fresh pairing code for the oko profile name, replacing any
// open one.
func (p *Pairing) NewCode(name string) (string, error) {
	if !nameRe.MatchString(name) {
		return "", errors.New("bad profile name")
	}
	b := make([]byte, codeLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = codeAlphabet[int(b[i])%len(codeAlphabet)]
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.code = string(b)
	p.codeName = name
	p.codeExp = p.now().Add(codeTTL)
	p.attempts = 0
	return p.code[:4] + "-" + p.code[4:], nil
}

// normCode drops separators and case, so "k7qf 3mzd" equals "K7QF-3MZD".
func normCode(s string) string {
	s = strings.ToUpper(s)
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
}

// beginPair spends one attempt of the open code for an extension at origin
// and returns the code to key the handshake with.
func (p *Pairing) beginPair(origin string) (string, error) {
	if !extOriginRe.MatchString(origin) {
		return "", errBadOrigin
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.code == "" {
		return "", errNoCode
	}
	if p.now().After(p.codeExp) {
		p.code = ""
		return "", errCodeExpired
	}
	if p.attempts >= codeAttempts {
		p.code = ""
		return "", errCodeBurned
	}
	p.attempts++
	return p.code, nil
}

// completePair stores the link key of the extension install at origin for the
// profile the code was opened for; the code is used up. The profile's earlier
// pairing, and the install's pairing under another profile, are replaced.
func (p *Pairing) completePair(code string, key []byte, origin, install string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.code != code {
		return "", errNoCode
	}
	p.code = ""
	e := Paired{Name: p.codeName, Install: install, Key: hex.EncodeToString(key), Origin: origin, PairedAt: p.now().UTC()}
	next := []Paired{}
	for _, o := range p.saved {
		if o.Name == e.Name || o.Origin == origin && o.Install == install {
			continue
		}
		next = append(next, o)
	}
	next = append(next, e)
	if err := p.saveLocked(next); err != nil {
		return "", err
	}
	return e.Name, nil
}

func (p *Pairing) saveLocked(list []Paired) error {
	b, _ := json.MarshalIndent(pairedFile{Pairings: list}, "", "  ")
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, p.path); err != nil {
		return err
	}
	p.saved = list
	return nil
}

// lookup finds the pairing of the extension install at origin. An install
// that has none yet may hold the key of a pairing made before install ids
// (legacy): it gets that key to prove, and adopt files the install id under
// it once it has.
func (p *Pairing) lookup(origin, install string) (e Paired, legacy bool, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, o := range p.saved {
		if o.Origin == origin && o.Install == install {
			return o, false, true
		}
	}
	if install != "" {
		for _, o := range p.saved {
			if o.Origin == origin && o.Install == "" {
				return o, true, true
			}
		}
	}
	return Paired{}, false, false
}

// adopt files install under the legacy pairing of name.
func (p *Pairing) adopt(name, install string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	next := append([]Paired(nil), p.saved...)
	for i := range next {
		if next[i].Name == name && next[i].Install == "" {
			next[i].Install = install
			_ = p.saveLocked(next)
			return
		}
	}
}

func (e Paired) key() []byte {
	k, _ := hex.DecodeString(e.Key)
	return k
}

// All returns the pairings, oldest first.
func (p *Pairing) All() []Paired {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Paired(nil), p.saved...)
}

// Resolve names the pairing a command for profile name goes to: name's own,
// else the only pairing there is (so a single paired Chrome profile answers
// whatever the extension profile is called), else name.
func (p *Pairing) Resolve(name string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, o := range p.saved {
		if o.Name == name {
			return name
		}
	}
	if len(p.saved) == 1 {
		return p.saved[0].Name
	}
	return name
}

// Get returns the pairing of profile name.
func (p *Pairing) Get(name string) (Paired, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, o := range p.saved {
		if o.Name == name {
			return o, true
		}
	}
	return Paired{}, false
}

// CodeOpen reports whether a pairing code is waiting to be entered, and for
// which profile.
func (p *Pairing) CodeOpen() (bool, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	open := p.code != "" && !p.now().After(p.codeExp)
	return open, p.codeName
}

// Unpair forgets the pairing of profile name; its key stops working.
func (p *Pairing) Unpair(name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.code = ""
	next := []Paired{}
	for _, o := range p.saved {
		if o.Name != name {
			next = append(next, o)
		}
	}
	if len(next) == 0 {
		p.saved = nil
		if err := os.Remove(p.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return p.saveLocked(next)
}
