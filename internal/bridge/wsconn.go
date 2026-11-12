package bridge

import (
	"net/http"
	"time"

	"github.com/gorilla/websocket"
)

// wsConn is the extension's websocket (/ext), read and written a whole
// message at a time.
//
// Chrome splits a large outgoing message (a screenshot, a big DOM or eval
// result) into continuation frames. golang.org/x/net/websocket hands each
// frame over as a message of its own, so the frame check saw part of a
// message and closed the extension link on every large answer.
// gorilla/websocket joins the fragments. /cdp stays on x/net: its clients are
// oko's own rod connections, which write every message as one frame and send
// a handshake key gorilla refuses.
type wsConn struct {
	c *websocket.Conn
	r *http.Request
}

var upgrader = websocket.Upgrader{
	ReadBufferSize:  64 << 10,
	WriteBufferSize: 64 << 10,
	// The guard has already checked host, loopback and Origin.
	CheckOrigin: func(*http.Request) bool { return true },
}

// newExtWS upgrades a request and runs h on the connection; the connection is
// closed when h returns.
func newExtWS(h func(*wsConn)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return // Upgrade has answered the request
		}
		c.SetReadLimit(maxMessage)
		ws := &wsConn{c: c, r: r}
		defer func() { _ = ws.Close() }()
		h(ws)
	})
}

// Request is the HTTP request that opened the connection.
func (w *wsConn) Request() *http.Request { return w.r }

// Receive reads the next whole message.
func (w *wsConn) Receive() (string, error) {
	_, b, err := w.c.ReadMessage()
	return string(b), err
}

// Send writes one text message. Callers serialise sends.
func (w *wsConn) Send(s string) error { return w.c.WriteMessage(websocket.TextMessage, []byte(s)) }

func (w *wsConn) SetReadDeadline(t time.Time) error  { return w.c.SetReadDeadline(t) }
func (w *wsConn) SetWriteDeadline(t time.Time) error { return w.c.SetWriteDeadline(t) }
func (w *wsConn) Close() error                       { return w.c.Close() }
