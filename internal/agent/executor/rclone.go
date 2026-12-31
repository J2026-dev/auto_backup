package executor

import (
	"os"

	"github.com/J2026-dev/auto_backup/pkg/rcloneconfig"
)

type RcloneConfig struct {
	Type         string
	Params       map[string]string
	PassObscured bool
}

func WriteRcloneConf(path string, config RcloneConfig) error {
	contents, err := rcloneconfig.Render(config.Type, config.Params, config.PassObscured)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err = file.Chmod(0o600); err == nil {
		_, err = file.WriteString(contents)
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	return closeErr
}
