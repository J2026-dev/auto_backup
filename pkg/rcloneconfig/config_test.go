package rcloneconfig

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestWebDAVEndpoint(t *testing.T) {
	for _, raw := range []string{"", "ftp://example.com", "https:///dav", "dav", "https://u:pw@example.org/dav", "https://example.org:0/dav", "https://example.org:65536/", "https://example.org:/", "https://example.org/dav#", "https://example.org/dav?", "https://example.org/dav?auth=secret", "https://example.org/dav\npass = X", "https://example.org\\bad"} {
		_, err := WebDAVEndpoint(raw)
		require.Error(t, err, raw)
		require.NotContains(t, err.Error(), "secret")
	}
	for _, raw := range []string{"https://example.org/dav", "https://example.org/remote.php/dav/files/user/", "http://[::1]:8080/备份%20files/"} {
		_, err := WebDAVEndpoint(raw)
		require.NoError(t, err, raw)
	}
}

func TestRenderSeparatesOptionsAndPreservesLegacyPass(t *testing.T) {
	params := map[string]string{"url": "https://dav.example.org/dav/", "pass": "already-obscured"}
	body, err := Render("webdav", params, true)
	require.NoError(t, err)
	require.Contains(t, body, "pass = already-obscured\n")
	require.Contains(t, body, "vendor = other\n")
	require.NotContains(t, params, "vendor")
	body, err = Render("s3", map[string]string{"bucket": "bucket-a", "provider": "Other"}, false)
	require.NoError(t, err)
	require.NotContains(t, body, "bucket")
	for _, key := range []string{"type", "bad\nparam", "[other]", "x=y"} {
		_, err = Render("s3", map[string]string{key: "x"}, false)
		require.Error(t, err)
	}
}
