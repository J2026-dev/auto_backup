package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"syscall"
	"time"

	"github.com/J2026-dev/auto_backup/internal/master/storagecheck/target"
)

// SameCredentialTarget compares the effective settings used by Send, including
// protocol defaults. A different recipient or chat is a different destination.
func SameCredentialTarget(kind string, previous, draft json.RawMessage) bool {
	old, err := NewNotifierFromConfig(kind, previous)
	if err != nil {
		return false
	}
	next, err := NewNotifierFromConfig(kind, draft)
	if err != nil {
		return false
	}
	switch a := old.(type) {
	case *TelegramNotifier:
		b := next.(*TelegramNotifier)
		return a.baseURL == b.baseURL && a.chatID == b.chatID
	case *WebhookNotifier:
		return a.url == next.(*WebhookNotifier).url
	case *EmailNotifier:
		x, y := a.config, next.(*EmailNotifier).config
		return x.SMTPHost == y.SMTPHost && x.SMTPPort == y.SMTPPort &&
			x.SMTPSecurity == y.SMTPSecurity && x.SMTPUsername == y.SMTPUsername &&
			x.From == y.From && slices.Equal(x.To, y.To) && slices.Equal(x.Cc, y.Cc) && slices.Equal(x.Bcc, y.Bcc)
	}
	return false
}

// Check the actual address selected by the dialer, not a separate DNS lookup.
func notificationDialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout, ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
		addr, err := netip.ParseAddrPort(address)
		if err != nil || !target.AllowedIP(addr.Addr()) {
			return errors.New("disallowed notification address")
		}
		return nil
	}}
}

// Direct connections only: a proxy doing its own DNS resolution would bypass
// the address check. Share connection pools, never follow redirects with secrets.
var notificationTransport = &http.Transport{
	DialContext:         notificationDialer(defaultHTTPTimeout).DialContext,
	ForceAttemptHTTP2:   true,
	IdleConnTimeout:     90 * time.Second,
	TLSHandshakeTimeout: defaultHTTPTimeout,
}

func notificationClient() *http.Client {
	return &http.Client{
		Transport:     notificationTransport,
		Timeout:       defaultHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
