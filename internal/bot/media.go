package bot

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/celestix/gotgproto"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type StreamClient struct {
	*gotgproto.Client
	media mediaConnection

	waitMu    sync.Mutex
	waitUntil time.Time
}

func (c *StreamClient) GetFile(ctx context.Context, dc int, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
	c.waitMu.Lock()
	wait := time.Until(c.waitUntil)
	c.waitMu.Unlock()
	if wait > 0 {
		return nil, fmt.Errorf("Telegram requested a download pause for this bot (%s remaining)", wait.Round(time.Second))
	}
	var res tg.UploadFileClass
	var err error
	telegramClient := c.Client.Client
	if dc == 0 || dc == telegramClient.Config().ThisDC {
		res, err = telegramClient.API().UploadGetFile(ctx, r)
	} else {
		res, err = c.media.get(ctx, dc, r, telegramClient.DC)
	}
	if delay, ok := tgerr.AsFloodWait(err); ok {
		until := time.Now().Add(max(time.Second, delay))
		c.waitMu.Lock()
		if until.After(c.waitUntil) {
			c.waitUntil = until
		}
		c.waitMu.Unlock()
	}
	return res, err
}

// Keep at most one foreign-DC connection per bot. Subsequent blocks and seeks
// go straight to the media's DC without a FILE_MIGRATE round trip per RPC.
type mediaConnection struct {
	mu   sync.RWMutex
	dc   int
	conn telegram.CloseInvoker
	api  *tg.Client
}

func (m *mediaConnection) get(ctx context.Context, dc int, r *tg.UploadGetFileRequest, open func(context.Context, int, int64) (telegram.CloseInvoker, error)) (tg.UploadFileClass, error) {
	m.mu.RLock()
	if m.api != nil && m.dc == dc {
		defer m.mu.RUnlock()
		return m.api.UploadGetFile(ctx, r)
	}
	m.mu.RUnlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m.api == nil || m.dc != dc {
		if m.conn != nil {
			_ = m.conn.Close()
			m.conn, m.api = nil, nil
		}
		conn, err := open(ctx, dc, 1)
		if err != nil {
			return nil, err
		}
		m.dc, m.conn, m.api = dc, conn, tg.NewClient(conn)
	}
	return m.api.UploadGetFile(ctx, r)
}
