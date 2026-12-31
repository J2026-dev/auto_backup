// Package rcloneconfig keeps the Master's connection test and the Agent's
// actual rclone remote identical. No config values are included in errors.
package rcloneconfig

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/J2026-dev/auto_backup/pkg/rcloneobscure"
)

var (
	backendName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	optionName  = regexp.MustCompile(`^[A-Za-z0-9_]+$`)
)

// WebDAVEndpoint accepts directory URLs, not web console links or credentials.
// URL fields are visible to the UI, unlike pass and bearer_token.
func WebDAVEndpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(raw, "?#\\") || strings.TrimSpace(raw) != raw || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("WebDAV requires an HTTP(S) directory URL without credentials, query or fragment")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, errors.New("invalid WebDAV URL port")
		}
	}
	return u, nil
}

func Validate(backend string, params map[string]string) error {
	if !backendName.MatchString(backend) {
		return errors.New("rclone type contains invalid characters")
	}
	for key, value := range params {
		switch {
		case strings.EqualFold(key, "type"):
			return errors.New("rclone config key is reserved")
		case !optionName.MatchString(key):
			return errors.New("rclone config key contains invalid characters")
		case strings.ContainsAny(value, "\r\n\x00"):
			return errors.New("rclone config value contains invalid characters")
		}
	}
	if backend == "webdav" {
		if _, err := WebDAVEndpoint(params["url"]); err != nil {
			return err
		}
		if vendor := params["vendor"]; vendor != "" && !backendName.MatchString(vendor) {
			return errors.New("invalid WebDAV vendor")
		}
	}
	return nil
}

// RemoteOptions returns a copy safe to send to an Agent. S3's bucket belongs
// in the repository path; it is not a backend option in rclone.conf.
func RemoteOptions(backend string, params map[string]string) map[string]string {
	options := make(map[string]string, len(params))
	maps.Copy(options, params)
	switch backend {
	case "s3":
		delete(options, "bucket")
	case "webdav":
		if options["vendor"] == "" {
			options["vendor"] = "other"
		}
	}
	return options
}

func Render(backend string, params map[string]string, passObscured bool) (string, error) {
	if err := Validate(backend, params); err != nil {
		return "", err
	}
	options := RemoteOptions(backend, params)
	var b strings.Builder
	fmt.Fprintf(&b, "[vaultfleet]\ntype = %s\n", backend)
	for _, key := range slices.Sorted(maps.Keys(options)) {
		value, err := rcloneobscure.ConfigValue(key, options[key], passObscured)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&b, "%s = %s\n", key, value)
	}
	return b.String(), nil
}
