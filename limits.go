package main

import (
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// Limits for the listener that faces the internet (or the tailnet). Everything
// here can be reached without a token, so each request is bounded in size and
// in how long it may take to arrive.
const (
	// maxTokenBody and maxAuthorizeBody are far above any real OAuth request.
	maxTokenBody     = 64 << 10
	maxAuthorizeBody = 64 << 10
	// maxMCPBody bounds one JSON-RPC request or batch. The largest real
	// payload is one file transfer: it fits exactly one maximum-size upload
	// (maxTransferEncodedBytes) plus envelope slack, so the file-tool caps
	// are always the binding constraint rather than the transport. Clients
	// moving several large files send them as separate requests.
	maxMCPBody = maxTransferEncodedBytes + 1<<20
	// publicBodyTimeout is how long a small request body may take to arrive.
	// Bodies with a larger declared size get a scaled deadline; see
	// bodyReadTimeout.
	publicBodyTimeout = 30 * time.Second
	// maxBodyReadTimeout caps the scaled deadline for large bodies.
	maxBodyReadTimeout = 6 * time.Minute
	// publicHeaderTimeout is how long the request line and headers may take.
	publicHeaderTimeout = 10 * time.Second
	// publicIdleTimeout closes keep-alive connections nobody is using. It is
	// longer than the idle timeout of the usual HTTP clients, so it is the
	// client that closes first and no request is lost to the race.
	publicIdleTimeout = 2 * time.Minute
	// maxPublicHeader bounds the request line and headers together.
	maxPublicHeader = 32 << 10
	// maxPublicConns bounds open connections, so that connections alone
	// cannot use up the memory of the PC. Each MCP session holds one
	// long-lived stream; this leaves room for far more than a PC serves.
	maxPublicConns = 256
)

// newPublicServer is the HTTP server for the public listener. It has no
// overall read or write timeout on purpose: GET /mcp is an event stream that
// stays open, and a tool call can take as long as the PC needs. The time
// limits are on the parts a client controls: the headers (here) and the body
// (readBody).
func newPublicServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: publicHeaderTimeout,
		IdleTimeout:       publicIdleTimeout,
		MaxHeaderBytes:    maxPublicHeader,
	}
}

// errBodyTooLarge and errBodyTimeout are the two ways readBody refuses.
var (
	errBodyTooLarge = errors.New("request body too large")
	errBodyTimeout  = errors.New("request body took too long")
)

// bodyReadFloorRate is the conservative transfer rate the scaled body
// deadline is computed from, in bytes per second. Funnel relays are slower
// than a LAN; at this floor the largest permitted body gets about three
// minutes.
const bodyReadFloorRate = 512 << 10

// bodyReadTimeout scales the base body timeout for large declared bodies.
// A file-transfer upload can legitimately be tens of megabytes and cannot
// arrive in thirty seconds over a slow relay; a small body keeps the tight
// deadline. The declared length comes from the client, but only authenticated
// clients reach the body read and the scaled deadline is capped regardless.
func bodyReadTimeout(base time.Duration, contentLength int64) time.Duration {
	if base <= 0 || contentLength <= 0 {
		return base
	}
	scaled := time.Duration(contentLength/bodyReadFloorRate) * time.Second
	if scaled < base {
		return base
	}
	if scaled > maxBodyReadTimeout {
		return maxBodyReadTimeout
	}
	return scaled
}

// readBody reads a request body of at most limit bytes that has to arrive
// within timeout (scaled for large declared bodies). Once the body is in, the
// deadline is taken off again: the server keeps reading the connection to
// notice a client that went away, and a deadline left in place would end a
// slow tool call as if the client had.
func readBody(w http.ResponseWriter, r *http.Request, limit int64, timeout time.Duration) ([]byte, error) {
	timeout = bodyReadTimeout(timeout, r.ContentLength)
	rc := http.NewResponseController(w)
	timed := timeout > 0 && rc.SetReadDeadline(time.Now().Add(timeout)) == nil
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		if timed {
			_ = rc.SetReadDeadline(time.Time{})
		}
		return raw, nil
	}
	// The connection is not reused after a body that failed to arrive. The
	// expired deadline stays, so the server cannot block again on the rest of
	// that body while it writes the refusal.
	w.Header().Set("Connection", "close")
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return nil, errBodyTooLarge
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return nil, errBodyTimeout
	}
	return nil, err
}

// bodyErrorStatus maps a readBody error to the HTTP status that reports it.
func bodyErrorStatus(err error) int {
	switch {
	case errors.Is(err, errBodyTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, errBodyTimeout):
		return http.StatusRequestTimeout
	}
	return http.StatusBadRequest
}

// limitListener lets at most n accepted connections be open at once. Further
// connections wait in the listen queue until one closes.
func limitListener(ln net.Listener, n int) net.Listener {
	return &limitedListener{Listener: ln, slots: make(chan struct{}, n), done: make(chan struct{})}
}

type limitedListener struct {
	net.Listener
	slots     chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitedConn{Conn: c, release: func() { <-l.slots }}, nil
}

func (l *limitedListener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return l.Listener.Close()
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.release)
	return err
}
