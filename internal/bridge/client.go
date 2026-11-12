package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/iamnikolie/oko/extension"
)

// Client is the oko CLI's handle on the bridge.
type Client struct {
	Dir  string
	Port int
	// Profile is the oko profile the client works for; the bridge drives
	// the Chrome profile paired for it (see Pairing.Resolve).
	Profile string
	secret  string
	ticket  string
}

// NewClient prepares a client for the bridge whose state lives under home,
// working for the oko profile DefaultName.
func NewClient(home string) (*Client, error) { return NewClientFor(home, DefaultName) }

// NewClientFor prepares a client working for oko profile name.
func NewClientFor(home, name string) (*Client, error) {
	dir := Dir(home)
	secret, err := ClientSecret(dir)
	if err != nil {
		return nil, err
	}
	return &Client{Dir: dir, Port: Port(), Profile: name, secret: secret}, nil
}

// CDPURL is the websocket URL oko commands attach to instead of Chrome's. It
// carries a ticket from the handshake, never the secret.
func (c *Client) CDPURL(ctx context.Context) (string, error) {
	if err := c.auth(ctx); err != nil {
		return "", err
	}
	return fmt.Sprintf("ws://127.0.0.1:%d/cdp/%s?profile=%s", c.Port, c.ticket, url.QueryEscape(c.Profile)), nil
}

// ErrNotOurBridge means something answers on the port that cannot prove it
// holds this oko home's client secret.
var ErrNotOurBridge = errors.New("not your oko bridge")

func (c *Client) post(ctx context.Context, path string, body interface{}) (*http.Response, error) {
	var rd io.Reader = http.NoBody
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/control/%s", c.Port, path), rd)
	if err != nil {
		return nil, err
	}
	if c.ticket != "" {
		req.Header.Set("X-Oko-Ticket", c.ticket)
	}
	if c.Profile != "" {
		req.Header.Set("X-Oko-Profile", c.Profile)
	}
	return (&http.Client{Timeout: 15 * time.Second}).Do(req)
}

// auth runs the handshake once per client: the bridge proves it holds the
// client secret first; only then does the CLI prove it and get a ticket. The
// secret itself never goes over the socket.
func (c *Client) auth(ctx context.Context) error {
	if c.ticket != "" {
		return nil
	}
	nonce, err := randomHex(16)
	if err != nil {
		return err
	}
	resp, err := c.post(ctx, "auth/start", map[string]string{"nonce": nonce})
	if err != nil {
		return err
	}
	var start struct {
		Nonce string `json:"nonce"`
		Proof string `json:"proof"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&start)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || !validNonce(start.Nonce) ||
		!hmacOK([]byte(c.secret), cliBridgeMsg(nonce, start.Nonce), start.Proof) {
		return fmt.Errorf("%w: something on 127.0.0.1:%d could not prove it holds this oko home's secret; "+
			"stop it, or set $OKO_EXT_PORT (and the same port in the extension popup)", ErrNotOurBridge, c.Port)
	}
	resp, err = c.post(ctx, "auth/finish", map[string]string{"nonce": start.Nonce, "proof": hmacHex([]byte(c.secret), cliClientMsg(nonce, start.Nonce))})
	if err != nil {
		return err
	}
	var fin struct {
		Ticket string `json:"ticket"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&fin)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || fin.Ticket == "" {
		return fmt.Errorf("bridge refused oko's proof (status %d)", resp.StatusCode)
	}
	c.ticket = fin.Ticket
	return nil
}

func (c *Client) do(ctx context.Context, path string, out interface{}) error {
	return c.doBody(ctx, path, nil, out)
}

func (c *Client) doBody(ctx context.Context, path string, body, out interface{}) error {
	if err := c.auth(ctx); err != nil {
		return err
	}
	resp, err := c.post(ctx, path, body)
	if err == nil && resp.StatusCode == http.StatusUnauthorized {
		// The bridge restarted and forgot the ticket: shake hands again.
		_ = resp.Body.Close()
		c.ticket = ""
		if err := c.auth(ctx); err != nil {
			return err
		}
		resp, err = c.post(ctx, path, body)
	}
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		return fmt.Errorf("bridge: %s", strings.TrimSpace(string(b)))
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// Status asks the running bridge for its state.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	err := c.do(ctx, "status", &st)
	return st, err
}

// Running reports whether the bridge answers.
func (c *Client) Running(ctx context.Context) bool {
	_, err := c.Status(ctx)
	return err == nil
}

// Ensure starts the bridge (a detached "oko _bridge") unless it runs. A
// bridge from another oko build is replaced, but only when it agrees that no
// command uses it (Replace): it would keep an outdated extension folder and
// tell the extension an outdated build. A busy one is kept and used.
func (c *Client) Ensure(ctx context.Context) error {
	if st, err := c.Status(ctx); err == nil {
		if st.Build == extension.Build() {
			return nil
		}
		if !st.Replace {
			// From before conditional replacement: it cannot prove it is
			// idle, so it is never stopped from here.
			fmt.Fprintf(os.Stderr, "oko: note: the running bridge is from an older oko; "+
				"run 'oko ext stop' when no oko command uses it, and the next command starts this one\n")
			return nil
		}
		if err := c.Replace(ctx, st); err != nil {
			return nil // busy or already changed: keep using it
		}
		if err := c.waitGone(ctx); err != nil {
			return err
		}
	} else if !isConnRefused(err) {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	logf, err := os.OpenFile(LogPath(c.Dir), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = logf.Close() }()
	cmd := exec.Command(self, "_bridge")
	cmd.Stdout, cmd.Stderr = logf, logf
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start bridge: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	for i := 0; i < 50; i++ {
		time.Sleep(100 * time.Millisecond)
		if _, err := c.Status(ctx); err == nil {
			return nil
		}
	}
	return fmt.Errorf("bridge did not start; see %s", LogPath(c.Dir))
}

func isConnRefused(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) || strings.Contains(err.Error(), "connection refused")
}

// WaitExtension waits until the extension is connected and has reported its
// tabs (or a moment longer for an extension that never does), and returns the
// bridge's state.
func (c *Client) WaitExtension(ctx context.Context) (Status, error) {
	var since time.Time // when it was first seen connected
	for {
		st, err := c.Status(ctx)
		if err != nil {
			return st, err
		}
		if st.Ready {
			return st, nil
		}
		if st.Connected {
			if since.IsZero() {
				since = time.Now()
			} else if time.Since(since) > 2*time.Second {
				return st, nil
			}
		}
		select {
		case <-ctx.Done():
			return st, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// NewCode opens a pairing code.
func (c *Client) NewCode(ctx context.Context) (string, error) {
	var r struct {
		Code string `json:"code"`
	}
	err := c.do(ctx, "pair", &r)
	return r.Code, err
}

// ReleaseAll asks the extension to give every tab back.
func (c *Client) ReleaseAll(ctx context.Context) error { return c.do(ctx, "release", nil) }

// Unpair forgets the paired extension.
func (c *Client) Unpair(ctx context.Context) error { return c.do(ctx, "unpair", nil) }

// Stop ends the bridge and waits until it is gone, so a command right after
// it starts a new one instead of finding the old one on its way out.
func (c *Client) Stop(ctx context.Context) error {
	if err := c.do(ctx, "stop", nil); err != nil {
		return err
	}
	return c.waitGone(ctx)
}

// Replace asks the bridge seen in st to end itself if, at that moment, no
// command is attached and no pairing code is open. The bridge decides that
// and stops admitting commands in one step, so a command that attached
// after st was taken is never cut off: the bridge refuses instead.
func (c *Client) Replace(ctx context.Context, st Status) error {
	return c.doBody(ctx, "replace", map[string]interface{}{"pid": st.PID, "build": st.Build}, nil)
}

func (c *Client) waitGone(ctx context.Context) error {
	for i := 0; i < 50; i++ {
		if _, err := c.Status(ctx); err != nil && isConnRefused(err) {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("the bridge did not stop")
}

// Serve runs the bridge in this process (the hidden "oko _bridge").
func Serve(home string) error {
	dir := Dir(home)
	secret, err := ClientSecret(dir)
	if err != nil {
		return err
	}
	port := Port()
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return fmt.Errorf("listen on 127.0.0.1:%d: %w (set $OKO_EXT_PORT to use another port, and the same port in the extension popup)", port, err)
	}
	_ = os.WriteFile(pidPath(dir), []byte(strconv.Itoa(os.Getpid())), 0o600)
	defer func() { _ = os.Remove(pidPath(dir)) }()
	logf("bridge on 127.0.0.1:%d, extension build %s", port, extension.Build())
	// Keep the folder Chrome loads the extension from at this oko's build;
	// a connected extension of another build then reloads itself from it.
	if err := extension.Write(UnpackedDir(home)); err != nil {
		logf("could not update the extension folder: %v", err)
	}
	srv := NewServer(port, secret, LoadPairing(pairingPath(dir)))
	srv.unpacked = UnpackedDir(home)
	return srv.Serve(ln)
}
