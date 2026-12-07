package types

import (
	"fmt"
	"time"
)

// DownloadPause is shared by all requests using the same bot.
type DownloadPause struct {
	Until time.Time
	Cause error
}

func (p *DownloadPause) Error() string {
	return fmt.Sprintf("bot download paused until %s", p.Until.Format(time.RFC3339))
}

func (p *DownloadPause) Unwrap() error { return p.Cause }
