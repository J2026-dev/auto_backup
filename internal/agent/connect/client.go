package connect

import (
	"context"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

const (
	writeTimeout              = 10 * time.Second
	pingInterval              = 30 * time.Second
	readTimeout               = 90 * time.Second
	maxInboundBytes           = 1 << 20
	maxQueuedMessages         = 16
	InitialBackoff            = time.Second
	MaxBackoff                = 5 * time.Minute
	BackoffFactor             = 2.0
	stableConnectionThreshold = 5 * time.Second
)

var ErrNotConnected = errors.New("not connected")

type MessageHandler func(msg protocol.Message)

type Client struct {
	serverURL string
	token     string
	handler   MessageHandler
	onConnect func()

	mu      sync.RWMutex
	conn    *websocket.Conn
	writeMu sync.Mutex
}

func NewClient(serverURL, token string, handler MessageHandler) *Client {
	return &Client{
		serverURL: serverURL,
		token:     token,
		handler:   handler,
	}
}

func (c *Client) SetOnConnect(fn func()) {
	c.onConnect = fn
}

func (c *Client) Run(ctx context.Context) {
	backoff := InitialBackoff
	for {
		if ctx.Err() != nil {
			c.Close()
			return
		}

		if err := c.connect(ctx); err != nil {
			log.Printf("agent websocket connect failed: %v", err)
			if !sleepWithContext(ctx, backoff) {
				c.Close()
				return
			}
			backoff = nextBackoff(backoff)
			continue
		}

		connectedAt := time.Now()
		c.readLoop(ctx)

		if ctx.Err() != nil {
			c.Close()
			return
		}

		shortLived := time.Since(connectedAt) < stableConnectionThreshold
		if !shortLived {
			backoff = InitialBackoff
		}
		if !sleepWithContext(ctx, backoff) {
			c.Close()
			return
		}
		if shortLived {
			backoff = nextBackoff(backoff)
		}
	}
}

func (c *Client) connect(ctx context.Context) error {
	wsURL, err := agentWebSocketURL(c.serverURL)
	if err != nil {
		return err
	}

	if c.token == "" || strings.ContainsAny(c.token, "\r\n") {
		return errors.New("invalid agent token")
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+c.token)
	conn, _, err := websocket.DefaultDialer.DialContext(ctx, wsURL, header)
	if err != nil {
		return err
	}

	c.setConn(conn)
	return nil
}

func (c *Client) readLoop(ctx context.Context) {
	conn := c.currentConn()
	if conn == nil {
		return
	}

	// Keep exactly one ordered dispatcher per connection. Even a slow policy
	// write or pending-result replay cannot prevent pong/control processing.
	inbox := make(chan protocol.Message, maxQueuedMessages)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if c.onConnect != nil && ctx.Err() == nil {
			c.onConnect()
		}
		for msg := range inbox {
			if ctx.Err() != nil {
				return
			}
			if c.handler != nil {
				c.handler(msg)
			}
		}
	}()
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				_ = conn.Close()
				return
			case <-stop:
				return
			case <-ticker.C:
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)); err != nil {
					_ = conn.Close()
					return
				}
			}
		}
	}()
	defer func() {
		close(stop)
		c.clearConn(conn)
		_ = conn.Close()
		close(inbox)
		<-done // no old dispatcher may run against the next connection
	}()
	conn.SetReadLimit(maxInboundBytes)
	refresh := func() error { return conn.SetReadDeadline(time.Now().Add(readTimeout)) }
	conn.SetPongHandler(func(string) error { return refresh() })
	for ctx.Err() == nil {
		if err := refresh(); err != nil {
			return
		}
		var msg protocol.Message
		if err := conn.ReadJSON(&msg); err != nil {
			if ctx.Err() == nil {
				log.Printf("agent websocket read failed: %v", err)
			}
			return
		}
		select {
		case inbox <- msg:
		case <-ctx.Done():
			return
		default:
			log.Printf("agent websocket dispatch queue full; reconnecting")
			return
		}
	}
}

func (c *Client) Send(msg protocol.Message) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	conn := c.currentConn()
	if conn == nil {
		return ErrNotConnected
	}
	err := conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err == nil {
		err = conn.WriteJSON(msg)
	}
	if err != nil {
		// A timed-out gorilla writer is unusable. Wake ReadJSON so Run redials.
		c.clearConn(conn)
		_ = conn.Close()
	}
	return err
}

func (c *Client) Close() {
	conn := c.currentConn()
	if conn != nil {
		_ = conn.Close()
	}
	c.clearConn(conn)
}

func nextBackoff(current time.Duration) time.Duration {
	if current <= 0 {
		return InitialBackoff
	}
	next := time.Duration(float64(current) * BackoffFactor)
	if next > MaxBackoff {
		return MaxBackoff
	}
	return next
}

func BackoffForAttempt(attempt int) time.Duration {
	backoff := InitialBackoff
	for i := 0; i < attempt; i++ {
		backoff = nextBackoff(backoff)
	}
	return backoff
}

func agentWebSocketURL(serverURL string) (string, error) {
	u, err := url.Parse(serverURL)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", errors.New("server URL must use http, https, ws, or wss")
	}
	if u.Host == "" {
		return "", errors.New("server URL must include a host")
	}

	basePath := strings.TrimRight(u.Path, "/")
	u.Path = basePath + "/ws/agent"
	if u.User != nil {
		return "", errors.New("server URL must not contain credentials")
	}
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	return u.String(), nil
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (c *Client) setConn(conn *websocket.Conn) {
	c.mu.Lock()
	previous := c.conn
	c.conn = conn
	c.mu.Unlock()

	if previous != nil && previous != conn {
		_ = previous.Close()
	}
}

func (c *Client) currentConn() *websocket.Conn {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.conn
}

func (c *Client) clearConn(conn *websocket.Conn) {
	c.mu.Lock()
	if c.conn == conn {
		c.conn = nil
	}
	c.mu.Unlock()
}
