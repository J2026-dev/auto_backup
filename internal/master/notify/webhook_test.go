package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebhookNotifierSendPostsNotifyMessage(t *testing.T) {
	var received map[string]any
	var headers http.Header

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		headers = r.Header.Clone()

		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &received))

		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	wh := NewWebhookNotifier(WebhookConfig{
		URL: server.URL,
		Headers: map[string]string{
			"Authorization": "Bearer secret",
			"X-Custom":      "value",
		},
	})
	wh.client.Transport = server.Client().Transport
	ts := time.Date(2026, 5, 18, 3, 0, 15, 0, time.UTC)

	err := wh.Send(context.Background(), NotifyMessage{
		Title:     "Backup Failed",
		Body:      "repository locked",
		Level:     LevelError,
		AgentName: "Tokyo-1",
		Timestamp: ts,
	})

	require.NoError(t, err)
	assert.Equal(t, "application/json", headers.Get("Content-Type"))
	assert.Equal(t, "Bearer secret", headers.Get("Authorization"))
	assert.Equal(t, "value", headers.Get("X-Custom"))
	assert.Equal(t, "Backup Failed", received["title"])
	assert.Equal(t, "repository locked", received["body"])
	assert.Equal(t, "error", received["level"])
	assert.Equal(t, "Tokyo-1", received["agent_name"])
	assert.Equal(t, ts.Format(time.RFC3339Nano), received["timestamp"])
}

func TestWebhookNotifierSendReturnsNon2xxErrorWithResponseText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("cannot brew notification"))
	}))
	defer server.Close()

	wh := NewWebhookNotifier(WebhookConfig{URL: server.URL})
	wh.client.Transport = server.Client().Transport

	err := wh.Send(context.Background(), NotifyMessage{Title: "Test", Timestamp: time.Now()})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "webhook returned status 418")
	assert.NotContains(t, err.Error(), "cannot brew notification")
}

func TestWebhookNotifierNon2xxErrorDoesNotLeakEchoedSecrets(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("failed for " + r.URL.String() + " auth " + r.Header.Get("Authorization")))
	}))
	defer server.Close()

	wh := NewWebhookNotifier(WebhookConfig{
		URL: server.URL + "/secret-path?token=abc123",
		Headers: map[string]string{
			"Authorization": "Bearer header-secret",
		},
	})
	wh.client.Transport = server.Client().Transport

	err := wh.Send(context.Background(), NotifyMessage{Title: "Test", Timestamp: time.Now()})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "webhook returned status 500")
	assert.NotContains(t, err.Error(), "secret-path")
	assert.NotContains(t, err.Error(), "token=abc123")
	assert.NotContains(t, err.Error(), "header-secret")
	assert.NotContains(t, err.Error(), "failed for")
}

func TestWebhookNotifierSendReturnsContextError(t *testing.T) {
	wh := NewWebhookNotifier(WebhookConfig{URL: "https://hooks.example.test/secret-token?sig=abc123"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := wh.Send(ctx, NotifyMessage{Title: "Test", Timestamp: time.Now()})

	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, err.Error(), "send webhook message")
	assert.NotContains(t, err.Error(), "secret-token")
	assert.NotContains(t, err.Error(), "sig=abc123")
	assert.NotContains(t, err.Error(), "hooks.example.test")
}

func TestWebhookNotifierNeverRetriesLocalhostAsAnotherHost(t *testing.T) {
	var receivedHosts []string
	wh := NewWebhookNotifier(WebhookConfig{URL: "http://localhost:9999/notify"})
	wh.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		receivedHosts = append(receivedHosts, req.URL.Host)
		return nil, errors.New("connection refused")
	})
	require.Error(t, wh.Send(context.Background(), NotifyMessage{}))
	assert.Equal(t, []string{"localhost:9999"}, receivedHosts)
}

func TestHTTPNotificationsDoNotFollowRedirects(t *testing.T) {
	wh := NewWebhookNotifier(WebhookConfig{URL: "https://hooks.example.test/send", Headers: map[string]string{"X-Custom": "secret"}})
	tg := NewTelegramNotifier(TelegramConfig{BotToken: "secret", ChatID: "chat"})
	for _, tc := range []struct {
		sender Notifier
		client *http.Client
	}{{wh, wh.client}, {tg, tg.client}} {
		t.Run(tc.sender.Type(), func(t *testing.T) {
			calls := 0
			tc.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: http.StatusTemporaryRedirect, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{"Location": {"https://other.example.test/"}}, Request: req}, nil
			})
			err := tc.sender.Send(t.Context(), NotifyMessage{})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "307")
			assert.NotContains(t, err.Error(), "secret")
			assert.Equal(t, 1, calls)
		})
	}
}

func TestWebhookNotifierSendErrorDoesNotLeakSecretURL(t *testing.T) {
	wh := NewWebhookNotifier(WebhookConfig{URL: "http://127.0.0.1:1/secret-path?token=abc123"})

	err := wh.Send(context.Background(), NotifyMessage{Title: "Test", Timestamp: time.Now()})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "send webhook message")
	assert.NotContains(t, err.Error(), "secret-path")
	assert.NotContains(t, err.Error(), "token=abc123")
	assert.NotContains(t, err.Error(), "127.0.0.1:1")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestWebhookNotifierType(t *testing.T) {
	wh := NewWebhookNotifier(WebhookConfig{URL: "https://example.com"})

	assert.Equal(t, "webhook", wh.Type())
}

func TestWebhookNotifierHasBoundedHTTPClientTimeout(t *testing.T) {
	wh := NewWebhookNotifier(WebhookConfig{URL: "https://example.com"})

	require.NotNil(t, wh.client)
	assert.Equal(t, defaultHTTPTimeout, wh.client.Timeout)
}
