package storagecheck

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWebDAVProbeLifecycle(t *testing.T) {
	for _, tc := range []struct {
		stage, message string
		calls          int
	}{
		{"ok", "", 4}, {"list", "listing", 1}, {"write", "upload", 3}, {"read", "download", 4},
		{"corrupt", "verification", 4}, {"cancel", "canceled", 4}, {"cleanup", "cleanup", 4},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := &fakeRunner{t: t}
			var remote string
			var data []byte
			r.onRun = func(t *testing.T, runCtx context.Context, conf string) error {
				args := r.args
				switch {
				case r.calls == 1:
					require.Equal(t, []string{"lsd", "vaultfleet:"}, args)
					b, err := os.ReadFile(conf)
					require.NoError(t, err)
					assert.Contains(t, string(b), "vendor = other\n")
					if tc.stage == "list" {
						return errors.New("listing failed")
					}
				case r.calls == 2:
					require.Equal(t, "copyto", args[0])
					require.Contains(t, args, "--immutable")
					remote = args[2]
					require.Regexp(t, `^vaultfleet:auto-backup-check-[A-Z2-7]+\.txt$`, remote)
					var err error
					data, err = os.ReadFile(args[1])
					require.NoError(t, err)
					require.NotEmpty(t, data)
					if tc.stage == "write" {
						return errors.New("denied: my-password")
					}
				case args[0] == "copyto":
					require.Equal(t, remote, args[1])
					require.Equal(t, filepath.Dir(conf), filepath.Dir(args[2]))
					switch tc.stage {
					case "read":
						return errors.New("denied: my-password")
					case "cancel":
						cancel()
						return runCtx.Err()
					case "corrupt":
						data[0] ^= 1
					}
					return os.WriteFile(args[2], data, 0o600)
				default:
					require.Equal(t, "deletefile", args[0])
					require.Equal(t, remote, args[1])
					require.NoError(t, runCtx.Err())
					_, ok := runCtx.Deadline()
					require.True(t, ok)
					if tc.stage == "cleanup" {
						return errors.New("denied: my-password")
					}
				}
				return nil
			}
			result := NewService(r).Test(ctx, Request{RcloneType: "webdav", RcloneConfig: map[string]string{"url": "https://dav.example.test/dav/", "pass": "my-password"}, VerifyWrite: true})
			assert.Equal(t, tc.stage == "ok", result.OK, result.Error)
			assert.Contains(t, result.Error, tc.message)
			assert.NotContains(t, result.Error, "my-password")
			assert.Equal(t, tc.calls, r.calls)
			assertTempConfigRemoved(t, r.configPath)
		})
	}
}

func TestWebDAVProbeRequiresExplicitOptIn(t *testing.T) {
	r := &fakeRunner{}
	result := NewService(r).Test(t.Context(), Request{RcloneType: "webdav", RcloneConfig: map[string]string{"url": "https://dav.example.test/dav"}})
	require.True(t, result.OK)
	require.Equal(t, 1, r.calls)
	require.Equal(t, "lsd", r.args[0])
	result = NewService(r).Test(t.Context(), Request{RcloneType: "s3", VerifyWrite: true})
	require.False(t, result.OK)
	require.Equal(t, 1, r.calls)
}
