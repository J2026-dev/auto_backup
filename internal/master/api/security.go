package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// The raw first-run secret is only available to the operator of the data volume.
// Rotate it on restart and never include it in exports or application logs.
func (h *AuthHandler) prepareBootstrap() error {
	n, err := h.userCount()
	if err != nil {
		return err
	}
	path := filepath.Join(h.DB.DataDir, "bootstrap.token")
	if n != 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	secret, err := generateTokenWithError("setup_")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(h.DB.DataDir, ".bootstrap-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := io.WriteString(f, secret+"\n")
	if err := f.Close(); err != nil {
		return err
	}
	if writeErr != nil {
		return writeErr
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	h.bootstrap = sha256.Sum256([]byte(secret))
	return nil
}

func validNewPassword(s string) bool {
	return len(s) >= 12 && len(s) <= 72 && strings.TrimSpace(s) != ""
}

// A CSRF value is bound to this random session and is not itself a login credential.
func csrfToken(session string) string {
	value := sha256.Sum256([]byte("auto_backup csrf v1\x00" + session))
	return hex.EncodeToString(value[:])
}

func reject(c *gin.Context, status int, msg string) {
	c.AbortWithStatusJSON(status, gin.H{"ok": false, "error": msg})
}

func requireCSRF(c *gin.Context) {
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		cookie, err := c.Cookie(sessionCookieName)
		if err != nil || subtle.ConstantTimeCompare([]byte(c.GetHeader("X-CSRF-Token")), []byte(csrfToken(cookie))) != 1 {
			reject(c, http.StatusForbidden, "invalid CSRF token")
			return
		}
	}
	c.Next()
}

type forwardedHTTPS struct{}

func requestIsSecure(r *http.Request) bool {
	return r != nil && (r.TLS != nil || r.Context().Value(forwardedHTTPS{}) == true)
}

// Only a configured direct peer may supply the forwarding headers. The proxy
// must preserve Host and replace X-Forwarded-Proto rather than appending it.
func proxyHeaders(r *gin.Engine, raw string) (gin.HandlerFunc, error) {
	var allowed []netip.Prefix
	var addresses []string
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		p, err := netip.ParsePrefix(item)
		if err != nil {
			a, err := netip.ParseAddr(item)
			if err != nil {
				return nil, fmt.Errorf("invalid trusted proxy %q", item)
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if p.Bits() == 0 {
			return nil, fmt.Errorf("refusing to trust all proxies")
		}
		allowed = append(allowed, p)
		addresses = append(addresses, p.String())
	}
	if err := r.SetTrustedProxies(addresses); err != nil {
		return nil, err
	}
	r.RemoteIPHeaders = []string{"X-Forwarded-For"}
	return func(c *gin.Context) {
		if strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
			ip, _, _ := net.SplitHostPort(c.Request.RemoteAddr)
			peer, _ := netip.ParseAddr(ip)
			for _, p := range allowed {
				if p.Contains(peer.Unmap()) {
					c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), forwardedHTTPS{}, true))
					break
				}
			}
		}
		c.Next()
	}, nil
}

func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	scheme := "http"
	if requestIsSecure(r) {
		scheme = "https"
	}
	expected, err := url.Parse(scheme + "://" + r.Host)
	if err != nil || expected.Hostname() == "" {
		return false
	}
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	for _, name := range []string{"Origin", "Referer"} {
		values := r.Header.Values(name)
		if len(values) == 0 {
			continue
		}
		if len(values) != 1 {
			return false
		}
		u, err := url.Parse(values[0])
		if err != nil || u.User != nil || u.Scheme != scheme || !strings.EqualFold(u.Hostname(), expected.Hostname()) || port(u) != port(expected) {
			return false
		}
		if name == "Origin" && (u.Path != "" || u.RawQuery != "" || u.Fragment != "") {
			return false
		}
	}
	return true
}

func apiGuard(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	r := c.Request
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		c.Next()
		return
	}
	if !sameOrigin(r) {
		reject(c, http.StatusForbidden, "cross-origin request rejected")
		return
	}
	content := r.Header.Get("Content-Type")
	media, _, err := mime.ParseMediaType(content)
	if c.FullPath() == "/api/system/import" {
		if err != nil || media != "multipart/form-data" {
			reject(c, http.StatusUnsupportedMediaType, "expected multipart/form-data")
			return
		}
		// Only authenticated imports get the longer upload window. Form parsing
		// is separately bounded by MaxBytesReader in the import handler.
		c.Next()
		return
	}
	if content != "" || r.ContentLength != 0 || r.Method == http.MethodPut || r.Method == http.MethodPatch {
		if err != nil || media != "application/json" {
			reject(c, http.StatusUnsupportedMediaType, "expected application/json")
			return
		}
	}
	const limit = 2 << 20
	if r.ContentLength > limit {
		reject(c, http.StatusRequestEntityTooLarge, "request too large")
		return
	}
	r.Body = http.MaxBytesReader(c.Writer, r.Body, limit)
	c.Next()
}

// A bounded global bucket and per-address buckets cover unauthenticated writes.
// Keep enrollment separate so password retries cannot starve node registration.
type requestBudget struct {
	mu    sync.Mutex
	end   time.Time
	total int
	byIP  map[string]int
}

func (b *requestBudget) allow(ip string, now time.Time, perIP, total int) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !now.Before(b.end) {
		b.end = now.Add(time.Minute)
		b.total = 0
		b.byIP = make(map[string]int)
	}
	if b.total >= total || b.byIP[ip] >= perIP {
		return false
	}
	b.byIP[ip]++
	b.total++
	return true
}

func publicWrite(perIP, total int) gin.HandlerFunc {
	var budget requestBudget
	return func(c *gin.Context) {
		if !budget.allow(c.ClientIP(), time.Now(), perIP, total) {
			c.Header("Retry-After", "60")
			reject(c, http.StatusTooManyRequests, "too many requests")
			return
		}
		const limit = 64 << 10
		r := c.Request
		if r.ContentLength > limit {
			reject(c, http.StatusRequestEntityTooLarge, "request too large")
			return
		}
		// Bound chunked input as well, including whitespace after a JSON object.
		data, err := io.ReadAll(http.MaxBytesReader(c.Writer, r.Body, limit))
		if err != nil {
			if _, ok := err.(*http.MaxBytesError); ok {
				reject(c, http.StatusRequestEntityTooLarge, "request too large")
			} else {
				reject(c, http.StatusBadRequest, "cannot read request")
			}
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		c.Next()
	}
}

func requireMetrics(sessions *SessionStore, token string) gin.HandlerFunc {
	auth := RequireAuth(sessions)
	return func(c *gin.Context) {
		if token != "" && subtle.ConstantTimeCompare([]byte(c.GetHeader("Authorization")), []byte("Bearer "+token)) == 1 {
			c.Next()
			return
		}
		auth(c)
	}
}
