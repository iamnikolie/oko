package bridge

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/iamnikolie/oko/extension"
)

// helloTimeout is how long a fresh /ext connection has to say who it is.
const helloTimeout = 10 * time.Second

// maxExtWaiting bounds /ext connections that have not authenticated yet: any
// local program or web page can open one, and each is held until its
// handshake ends.
const maxExtWaiting = 8

// extConn is the live link to the paired extension.
type extConn struct {
	ws     *wsConn
	sendMu sync.Mutex
	// ch authenticates every frame once the handshake is done; nil before.
	// Writes go through sendMu; only the read loop opens frames.
	ch *channel

	mu      sync.Mutex
	next    int64
	pending map[int64]chan extMsg
	closed  chan struct{}
	once    sync.Once
}

// extReq is a request to the extension. Ops: cdp (chrome.debugger.sendCommand
// on a handed-over tab), createTab, closeTab, activateTab, releaseAll.
type extReq struct {
	ID         int64           `json:"id"`
	Op         string          `json:"op"`
	TabID      int             `json:"tabId,omitempty"`
	SessionID  string          `json:"sessionId,omitempty"`
	Method     string          `json:"method,omitempty"`
	Params     json.RawMessage `json:"params,omitempty"`
	URL        string          `json:"url,omitempty"`
	NewWindow  bool            `json:"newWindow,omitempty"`
	Background bool            `json:"background,omitempty"`
}

type extError struct {
	Code    int    `json:"code,omitempty"`
	Message string `json:"message"`
}

// extMsg is anything the extension sends: a hello, a reply (id) or an event
// (ev).
type extMsg struct {
	Type      string `json:"type,omitempty"`
	Pub       string `json:"pub,omitempty"`
	Nonce     string `json:"nonce,omitempty"`
	Proof     string `json:"proof,omitempty"`
	Version   string `json:"version,omitempty"`
	Build     string `json:"build,omitempty"`
	Install   string `json:"install,omitempty"`
	Product   string `json:"product,omitempty"`
	UserAgent string `json:"userAgent,omitempty"`

	ID     int64           `json:"id,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *extError       `json:"error,omitempty"`

	Ev        string            `json:"ev,omitempty"`
	TabID     int               `json:"tabId,omitempty"`
	SessionID string            `json:"sessionId,omitempty"`
	Method    string            `json:"method,omitempty"`
	Params    json.RawMessage   `json:"params,omitempty"`
	Tabs      []Tab             `json:"tabs,omitempty"`
	Released  map[string]string `json:"released,omitempty"` // Chrome tab id → why the extension let go of it
	AllowNew  bool              `json:"allowNew,omitempty"`
}

func (e *extConn) send(v interface{}) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	e.sendMu.Lock()
	defer e.sendMu.Unlock()
	frame := string(b)
	if e.ch != nil {
		frame = e.ch.seal(b)
	}
	_ = e.ws.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return e.ws.Send(frame)
}

func (e *extConn) close() {
	e.once.Do(func() {
		close(e.closed)
		_ = e.ws.Close()
		e.mu.Lock()
		for id, ch := range e.pending {
			ch <- extMsg{ID: id, Error: &extError{Message: errExtOffline.Error()}}
			delete(e.pending, id)
		}
		e.mu.Unlock()
	})
}

func (s *Server) extHandler() http.Handler {
	return newExtWS(func(ws *wsConn) {
		origin := ws.Request().Header.Get("Origin")
		s.mu.Lock()
		full := s.extWaiting >= maxExtWaiting
		if !full {
			s.extWaiting++
		}
		s.mu.Unlock()
		if full {
			_ = ws.Send(`{"type":"refused","reason":"too many connections waiting to authenticate"}`)
			return
		}
		var once sync.Once
		authenticated := func() {
			once.Do(func() {
				s.mu.Lock()
				s.extWaiting--
				s.mu.Unlock()
			})
		}
		defer authenticated()
		_ = ws.SetReadDeadline(time.Now().Add(helloTimeout))
		raw, err := ws.Receive()
		if err != nil {
			return
		}
		var hello extMsg
		_ = json.Unmarshal([]byte(raw), &hello)
		e := &extConn{ws: ws, pending: map[int64]chan extMsg{}, closed: make(chan struct{})}
		refuse := func(reason string) {
			logf("extension refused (%s): %s", origin, reason)
			_ = e.send(map[string]string{"type": "refused", "reason": reason})
			_ = ws.Close()
		}
		if hello.Install != "" && !installRe.MatchString(hello.Install) {
			refuse("bad install id")
			return
		}
		var ch *channel
		var name string
		switch hello.Type {
		case "pair":
			ch, name, err = s.pairHandshake(e, origin, hello)
		case "hello":
			ch, name, err = s.helloHandshake(e, origin, hello)
		default:
			err = errors.New("expected hello or pair (an extension from before mutual authentication: reload it and pair again)")
		}
		if err != nil {
			refuse(err.Error())
			return
		}
		_ = ws.SetReadDeadline(time.Time{})
		authenticated()
		e.sendMu.Lock()
		e.ch = ch
		e.sendMu.Unlock()
		h := s.hub(name)
		h.attachExt(e, hello, s.unpacked)
		defer h.detachExt(e)
		for {
			frame, err := ws.Receive()
			if err != nil {
				return
			}
			body, err := ch.open(frame)
			if err != nil {
				logf("extension link closed: %v (something else on the link, or an extension from before frame authentication: reload it)", err)
				return
			}
			var m extMsg
			if err := json.Unmarshal(body, &m); err != nil {
				continue
			}
			h.fromExt(e, m)
		}
	})
}

func (s *hub) attachExt(e *extConn, hello extMsg, unpacked string) {
	s.mu.Lock()
	old := s.ext
	s.ext = e
	s.version, s.product, s.userAgent, s.extBuild = hello.Version, hello.Product, hello.UserAgent, hello.Build
	s.tabsSeen = false
	s.mu.Unlock()
	if old != nil {
		old.close()
	}
	build := extension.Build()
	note := ""
	if hello.Build != build {
		note = ", runs build " + orNone(hello.Build) + ", oko carries " + build
	}
	logf("extension connected for oko -p %s (version %s, %s%s)", s.name, hello.Version, hello.Product, note)
	// The first authenticated frame: the build this oko carries. An extension
	// that runs another build reloads itself when its folder already holds
	// this one (background.js).
	_ = e.send(map[string]string{"type": "build", "build": build, "dir": unpacked, "profile": s.name})
}

func orNone(s string) string {
	if s == "" {
		return "(none: from before builds)"
	}
	return s
}

func (s *hub) detachExt(e *extConn) {
	e.close()
	s.mu.Lock()
	if s.ext == e {
		s.ext = nil
		logf("extension for oko -p %s disconnected", s.name)
	}
	s.mu.Unlock()
}

// dropExt closes the extension link (after unpairing).
func (s *hub) dropExt(reason string) {
	s.mu.Lock()
	e := s.ext
	s.mu.Unlock()
	if e != nil {
		_ = e.send(map[string]string{"type": "refused", "reason": reason})
		e.close()
	}
}

func (s *hub) fromExt(e *extConn, m extMsg) {
	switch {
	case m.ID != 0 && m.Ev == "":
		e.mu.Lock()
		ch := e.pending[m.ID]
		delete(e.pending, m.ID)
		e.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	case m.Ev == "tabs":
		s.updateTabs(m.Tabs, m.AllowNew, m.Released)
	case m.Ev == "cdp":
		s.routeEvent(m.TabID, m.SessionID, m.Method, m.Params)
	}
}

// receive reads one message of the handshake.
func (e *extConn) receive(d time.Duration) (extMsg, error) {
	_ = e.ws.SetReadDeadline(time.Now().Add(d))
	raw, err := e.ws.Receive()
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return extMsg{}, fmt.Errorf("handshake: no answer within %s", d)
		}
		// The extension checks the bridge's proof first and hangs up when it
		// fails: it holds another pairing key than this bridge.
		return extMsg{}, errors.New("handshake: the extension hung up: it holds another pairing key " +
			"(this profile was paired again elsewhere; pair this Chrome profile again to use it)")
	}
	var m extMsg
	err = json.Unmarshal([]byte(raw), &m)
	return m, err
}

// pairHandshake runs the one-time pairing (see crypto.go) and returns the
// session channel and the oko profile the extension is now paired for.
func (s *Server) pairHandshake(e *extConn, origin string, hello extMsg) (*channel, string, error) {
	bad := errors.New("bad pairing request")
	if !validNonce(hello.Nonce) {
		return nil, "", bad
	}
	pubExtBytes, err := hex.DecodeString(hello.Pub)
	if err != nil {
		return nil, "", bad
	}
	pubExt, err := ecdh.P256().NewPublicKey(pubExtBytes)
	if err != nil {
		return nil, "", bad
	}
	code, err := s.pair.beginPair(origin)
	if err != nil {
		return nil, "", err
	}
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	shared, err := priv.ECDH(pubExt)
	if err != nil {
		return nil, "", bad
	}
	nonce, err := randomHex(16)
	if err != nil {
		return nil, "", err
	}
	pubBridge := hex.EncodeToString(priv.PublicKey().Bytes())
	tr := pairTranscript(origin, hello.Pub, pubBridge, hello.Nonce, nonce)
	ck := codeKey(code, nonce)
	if err := e.send(map[string]string{"type": "pair-challenge", "pub": pubBridge, "nonce": nonce, "proof": hmacHex(ck, "bridge|"+tr)}); err != nil {
		return nil, "", err
	}
	m, err := e.receive(2 * time.Minute)
	if err != nil {
		return nil, "", err
	}
	if m.Type != "pair-confirm" || !hmacOK(ck, "ext|"+tr, m.Proof) {
		return nil, "", errCodeWrong
	}
	key := hmacSum(shared, "oko-key|"+tr)
	name, err := s.pair.completePair(code, key, origin, hello.Install)
	if err != nil {
		return nil, "", err
	}
	logf("paired with %s for oko -p %s", origin, name)
	if old := s.hub(name); old != nil {
		old.dropExt("this oko profile was paired with another Chrome profile")
	}
	if err := e.send(map[string]string{"type": "paired"}); err != nil {
		return nil, "", err
	}
	return newChannel(key, origin, hello.Nonce, nonce, true), name, nil
}

// helloHandshake authenticates a returning extension both ways and returns
// the session channel and the oko profile it is paired for.
func (s *Server) helloHandshake(e *extConn, origin string, hello extMsg) (*channel, string, error) {
	p, legacy, ok := s.pair.lookup(origin, hello.Install)
	if !ok {
		if len(s.pair.All()) == 0 {
			return nil, "", errors.New("not paired: run 'oko ext pair' and enter the code in the popup")
		}
		return nil, "", errors.New("this Chrome profile is not paired with oko: run 'oko ext pair -p <name>' " +
			"(a name for this Chrome profile, e.g. work) and enter the code in the popup")
	}
	if !validNonce(hello.Nonce) {
		return nil, "", errors.New("bad hello")
	}
	key := p.key()
	nonce, err := randomHex(16)
	if err != nil {
		return nil, "", err
	}
	if err := e.send(map[string]string{"type": "challenge", "nonce": nonce, "proof": hmacHex(key, helloBridgeMsg(origin, hello.Nonce, nonce))}); err != nil {
		return nil, "", err
	}
	m, err := e.receive(helloTimeout)
	if err != nil {
		return nil, "", err
	}
	if m.Type != "auth" || !hmacOK(key, helloExtMsg(origin, hello.Nonce, nonce), m.Proof) {
		return nil, "", errors.New("extension could not prove the pairing: run 'oko ext pair' and enter the code in the popup")
	}
	if legacy {
		// It proved the key of the pairing from before install ids: from
		// now on that pairing is this install's.
		s.pair.adopt(p.Name, hello.Install)
	}
	if err := e.send(map[string]string{"type": "welcome"}); err != nil {
		return nil, "", err
	}
	return newChannel(key, origin, hello.Nonce, nonce, true), p.Name, nil
}

// extCall sends one request to the extension and waits for its answer.
func (s *hub) extCall(ctx context.Context, req extReq) (json.RawMessage, error) {
	s.mu.Lock()
	e := s.ext
	s.mu.Unlock()
	if e == nil {
		return nil, errExtOffline
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, extCallTimeout)
		defer cancel()
	}
	ch := make(chan extMsg, 1)
	e.mu.Lock()
	e.next++
	req.ID = e.next
	e.pending[req.ID] = ch
	e.mu.Unlock()
	if err := e.send(req); err != nil {
		e.mu.Lock()
		delete(e.pending, req.ID)
		e.mu.Unlock()
		return nil, errExtOffline
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, &cdpError{Code: orDefault(m.Error.Code, -32000), Message: m.Error.Message}
		}
		if len(m.Result) == 0 || string(m.Result) == "null" {
			return json.RawMessage("{}"), nil
		}
		return m.Result, nil
	case <-ctx.Done():
		e.mu.Lock()
		delete(e.pending, req.ID)
		e.mu.Unlock()
		return nil, errors.New("the oko extension did not answer in time")
	case <-e.closed:
		return nil, errExtOffline
	}
}

func orDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}
