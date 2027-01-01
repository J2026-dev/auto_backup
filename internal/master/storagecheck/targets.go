package storagecheck

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strings"

	"github.com/J2026-dev/auto_backup/internal/master/storagecheck/target"
)

// Probing runs on the Master, not the Agent. Do not let a draft select local
// files, command helpers, alternate transports or ambient credential sources.
var probeOptions = map[string]string{
	"s3":     "provider endpoint bucket region access_key_id secret_access_key session_token force_path_style location_constraint acl storage_class no_check_bucket use_dual_stack use_accelerate_endpoint",
	"sftp":   "host port user pass key_pem key_file_pass shell_type disable_hashcheck",
	"webdav": "url vendor user pass bearer_token pacer_min_sleep encoding",
}

var bucketName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func ValidateTestRequest(request Request) error {
	if err := ValidateRequest(request); err != nil {
		return err
	}
	_, err := probeHost(request)
	return err
}

func probeHost(request Request) (string, error) {
	allowed, ok := probeOptions[request.RcloneType]
	if !ok {
		return "", errors.New("connection tests support only S3, SFTP and WebDAV")
	}
	cfg := request.RcloneConfig
	for key, val := range cfg {
		if !strings.Contains(" "+allowed+" ", " "+key+" ") || val == "[redacted]" {
			return "", errors.New("unsupported connection test option")
		}
	}
	switch request.RcloneType {
	case "sftp":
		if !target.ValidHost(cfg["host"]) || (cfg["port"] != "" && !target.ValidPort(cfg["port"])) {
			return "", errors.New("invalid SFTP test target")
		}
		if cfg["pass"] == "" && cfg["key_pem"] == "" {
			return "", errors.New("SFTP test requires explicit credentials")
		}
		return cfg["host"], nil
	case "s3":
		if bucket := S3BucketPathSegment(cfg["bucket"]); bucket != "" && !bucketName.MatchString(bucket) {
			return "", errors.New("invalid S3 test bucket")
		}
		endpoint := cfg["endpoint"]
		if endpoint == "" {
			return "", nil
		} // Provider default.
		if !strings.Contains(endpoint, "://") {
			endpoint = "https://" + endpoint
		}
		u, err := target.HTTPURL(endpoint)
		if err != nil || strings.Contains(endpoint, "?") {
			return "", errors.New("invalid S3 test endpoint")
		}
		return u.Hostname(), nil
	default: // WebDAV
		u, err := target.HTTPURL(cfg["url"])
		if err != nil {
			return "", err
		}
		return u.Hostname(), nil
	}
}

// rclone performs its own subsequent DNS lookup. This preflight rejects known
// local destinations, but does not replace outbound network policy for rclone.
func (ExecRunner) checkHost(ctx context.Context, host string) error {
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return errors.New("cannot resolve storage test target")
	}
	for _, ip := range ips {
		if !target.AllowedIP(ip) {
			return errors.New("disallowed storage test address")
		}
	}
	return nil
}
