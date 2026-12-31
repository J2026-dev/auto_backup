// Package backupschedule defines the exact schedule syntax shared by the Master and Agent.
package backupschedule

import (
	"errors"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

var parser = cron.NewParser(cron.SecondOptional | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

func Parse(expr string) (cron.Schedule, error) {
	expr = strings.TrimSpace(expr)
	if interval, ok := strings.CutPrefix(expr, "@every "); ok {
		if d, err := time.ParseDuration(interval); err != nil || d < time.Second {
			return nil, errors.New("schedule interval must be at least one second")
		}
	}
	// cron's timezone parser requires a space after the zone.
	if (strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ=")) && !strings.Contains(expr, " ") {
		return nil, errors.New("missing schedule after time zone")
	}
	return parser.Parse(expr)
}
