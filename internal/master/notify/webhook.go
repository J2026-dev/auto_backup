package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/J2026-dev/auto_backup/internal/master/storagecheck/target"
	"golang.org/x/net/http/httpguts"
)

type WebhookConfig struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
}

type WebhookNotifier struct {
	url     string
	headers map[string]string
	client  *http.Client
}

func NewWebhookNotifier(config WebhookConfig) *WebhookNotifier {
	headers := make(map[string]string, len(config.Headers))
	for key, value := range config.Headers {
		headers[key] = value
	}

	return &WebhookNotifier{
		url:     config.URL,
		headers: headers,
		client:  notificationClient(),
	}
}

func (n *WebhookNotifier) Send(ctx context.Context, msg NotifyMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal webhook message: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.url, bytes.NewReader(data))
	if err != nil {
		return sanitizedSendError{op: "create webhook request", err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	for key, value := range n.headers {
		req.Header.Set(key, value)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		return sanitizedSendError{op: "send webhook message", err: err}
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("webhook returned status %d", resp.StatusCode)
	}

	return nil
}

func (n *WebhookNotifier) Type() string {
	return "webhook"
}

func validateWebhookURL(rawURL string) error {
	if _, err := target.HTTPURL(rawURL); err != nil {
		return fmt.Errorf("invalid or disallowed http(s) webhook url")
	}
	return nil
}

func validateWebhookHeaders(headers map[string]string) error {
	seen := make(map[string]bool, len(headers))
	for key, value := range headers {
		name := strings.ToLower(key)
		if seen[name] || !httpguts.ValidHeaderFieldName(key) || !httpguts.ValidHeaderFieldValue(value) || value == "[redacted]" {
			return fmt.Errorf("invalid webhook header")
		}
		seen[name] = true
		switch name {
		case "host", "connection", "proxy-authorization", "proxy-connection", "transfer-encoding", "content-length", "upgrade", "trailer", "forwarded", "x-forwarded-host", "x-forwarded-proto", "x-original-url", "x-rewrite-url":
			return fmt.Errorf("unsupported webhook header")
		}
	}
	return nil
}
