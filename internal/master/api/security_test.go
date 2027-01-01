package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestBootstrapRequiresLocalFileAndConsumesOnce(t *testing.T) {
	s := setupRouterAssembly(t)
	path := filepath.Join(s.database.DataDir, "bootstrap.token")
	first := bootstrapTokenForTest(t, s.database)
	stat, err := os.Stat(path)
	require.NoError(t, err)
	require.Zero(t, stat.Mode().Perm()&0077)
	s.router = NewRouter(RouterConfig{Database: s.database})
	second := bootstrapTokenForTest(t, s.database)
	require.NotEqual(t, first, second)
	body := map[string]string{"username": "owner", "password": "initial-password"}
	for _, bad := range []string{"", first} {
		body["bootstrap_token"] = bad
		require.Equal(t, http.StatusForbidden, postJSON(t, s.router, "/api/auth/init", body).Code)
	}
	body["bootstrap_token"] = second
	w := postJSON(t, s.router, "/api/auth/init", body)
	require.Equal(t, http.StatusOK, w.Code)
	require.NotContains(t, w.Body.String(), second)
	require.NoFileExists(t, path)
	require.Equal(t, http.StatusBadRequest, postJSON(t, s.router, "/api/auth/init", body).Code)
}

func TestSessionWritesRequireMatchingOriginAndCSRF(t *testing.T) {
	s := setupRouterAssembly(t)
	body := map[string]string{"username": "owner", "password": "initial-password", "bootstrap_token": bootstrapTokenForTest(t, s.database)}
	init := postJSON(t, s.router, "/api/auth/init", body)
	session := getSessionCookie(t, init)
	csrf := requireMap(t, parseJSON(t, init)["data"])["csrf_token"].(string)
	require.NotEmpty(t, csrf)
	delete(body, "bootstrap_token")
	second := postJSON(t, s.router, "/api/auth/login", body)
	other := getSessionCookie(t, second)
	otherCSRF := requireMap(t, parseJSON(t, second)["data"])["csrf_token"].(string)
	require.NotEqual(t, csrf, otherCSRF)
	for _, tc := range []struct {
		origin, referer, token, media string
		status                        int
	}{
		{"", "", "", "application/json", 403},
		{"", "", otherCSRF, "application/json", 403},
		{"http://example.com:9000", "", csrf, "application/json", 403},
		{"https://example.com", "", csrf, "application/json", 403},
		{"null", "", csrf, "application/json", 403},
		{"", "http://other.example.com/form", csrf, "application/json", 403},
		{"http://example.com", "", csrf, "text/plain", 415},
		{"http://example.com", "http://example.com/system", csrf, "application/json; charset=utf-8", 200},
	} {
		req := httptest.NewRequest("PUT", "/api/system/password", strings.NewReader(`{"current_password":"initial-password","new_password":"replacement-password"}`))
		req.AddCookie(session)
		req.Header.Set("Content-Type", tc.media)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		if tc.referer != "" {
			req.Header.Set("Referer", tc.referer)
		}
		req.Header.Set("X-CSRF-Token", tc.token)
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		require.Equal(t, tc.status, w.Code, w.Body.String())
	}
	for _, cookie := range []*http.Cookie{session, other} {
		req := httptest.NewRequest("GET", "/api/agents", nil)
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		require.Equal(t, http.StatusUnauthorized, w.Code)
	}
}

func TestPublicRequestLimitsAndMetrics(t *testing.T) {
	t.Setenv("AUTO_BACKUP_METRICS_TOKEN", "read-metrics-only")
	t.Setenv("AUTO_BACKUP_TRUSTED_PROXIES", "")
	s := setupRouterAssembly(t)
	for _, route := range []string{"/api/auth/init", "/api/auth/login", "/api/agent/enroll"} {
		req := httptest.NewRequest("POST", route, bytes.NewReader(make([]byte, (64<<10)+1)))
		req.Header.Set("Content-Type", "application/json")
		req.ContentLength = -1
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, req)
		require.Equal(t, http.StatusRequestEntityTooLarge, w.Code)
	}
	for i := 0; i < 10; i++ {
		w := postJSON(t, s.router, "/api/auth/login", map[string]string{})
		if i == 9 {
			require.Equal(t, http.StatusTooManyRequests, w.Code)
			require.NotEmpty(t, w.Header().Get("Retry-After"))
		} else {
			require.Equal(t, http.StatusBadRequest, w.Code)
		}
	}
	req := httptest.NewRequest("GET", "/metrics", nil)
	req.Header.Set("Authorization", "Bearer read-metrics-only")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	require.Equal(t, 200, w.Code)
	req = httptest.NewRequest("GET", "/api/auth/check", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	require.False(t, requestIsSecure(req))
	w = httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}

func TestGlobalRequestBudgetExpires(t *testing.T) {
	var budget requestBudget
	now := time.Unix(3, 0)
	require.True(t, budget.allow("one", now, 1, 2))
	require.False(t, budget.allow("one", now, 1, 2))
	require.True(t, budget.allow("two", now, 1, 2))
	require.False(t, budget.allow("three", now, 1, 2))
	require.True(t, budget.allow("one", now.Add(time.Minute), 1, 2))
}
