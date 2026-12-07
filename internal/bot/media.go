package bot

import (
	"context"
	"errors"
	"sync"
	"time"

	"EverythingSuckz/fsb/internal/types"
	"EverythingSuckz/fsb/internal/utils"
	"github.com/celestix/gotgproto/storage"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type StreamClient struct {
	*telegram.Client
	Self  *tg.User
	peers *storage.PeerStorage
	media mediaConnection

	waitMu    sync.Mutex
	waitUntil time.Time
}

func (c *StreamClient) File(ctx context.Context, messageID int) (*types.File, error) {
	return utils.FileFromMessage(ctx, c.API(), c.peers, messageID)
}

func (c *StreamClient) GetFile(ctx context.Context, dc int, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
	c.waitMu.Lock()
	until := c.waitUntil
	c.waitMu.Unlock()
	if time.Now().Before(until) {
		return nil, &types.DownloadPause{Until: until}
	}
	var res tg.UploadFileClass
	var err error
	client := c.Client
	if dc == 0 || dc == client.Config().ThisDC {
		res, err = client.API().UploadGetFile(ctx, r)
	} else {
		res, err = c.media.get(ctx, dc, r, c.openMedia)
	}

	delay, flood := tgerr.AsFloodWait(err)
	if flood || errors.Is(err, context.DeadlineExceeded) {
		if !flood {
			// Let healthy bots serve the next blocks after this route timed out.
			delay = 2 * time.Second
		}
		c.waitMu.Lock()
		until = time.Now().Add(max(time.Second, delay))
		if c.waitUntil.After(until) {
			until = c.waitUntil
		}
		c.waitUntil = until
		c.waitMu.Unlock()
		if flood {
			return nil, &types.DownloadPause{Until: until, Cause: err}
		}
	}
	return res, err
}

type openDC func(context.Context, int, int64) (telegram.CloseInvoker, error)

func (c *StreamClient) openMedia(ctx context.Context, dc int, maxConn int64) (telegram.CloseInvoker, error) {
	client := c.Client
	return openMediaDC(ctx, dc, maxConn, client.Config().DCOptions, client.MediaOnly, client.DC)
}

// Try the file DC's advertised media transport. Reserve time for the ordinary
// endpoint when a host cannot reach the dedicated media address.
func openMediaDC(ctx context.Context, dc int, maxConn int64, options []tg.DCOption, media, regular openDC) (telegram.CloseInvoker, error) {
	for _, opt := range options {
		if opt.ID != dc || !opt.MediaOnly || opt.CDN {
			continue
		}
		timeout := 4 * time.Second
		if deadline, ok := ctx.Deadline(); ok {
			timeout = min(timeout, time.Until(deadline)/2)
		}
		first, cancel := context.WithTimeout(ctx, timeout)
		conn, err := media(first, dc, maxConn)
		cancel()
		if err == nil {
			return conn, nil
		}
		if _, flood := tgerr.AsFloodWait(err); flood || ctx.Err() != nil {
			return nil, err
		}
		break
	}
	return regular(ctx, dc, maxConn)
}

// A helper may finish foreign-DC authorization while the admin opens the link.
// Never displace an in-flight transfer, queue a warmup or open a second pool.
func (c *StreamClient) WarmMedia(ctx context.Context, dc int, timeout time.Duration) {
	if dc != 0 && dc != c.Client.Config().ThisDC {
		c.media.warm(ctx, dc, timeout, c.openMedia)
	}
}

// gotd leases the one foreign connection to one RPC at a time. The gate also
// makes waiting for a warmup or an old seek interruptible by request context.
type mediaConnection struct {
	busy chan struct{}
	dc   int
	conn telegram.CloseInvoker
	api  *tg.Client
}

func newMediaConnection() mediaConnection {
	return mediaConnection{busy: make(chan struct{}, 1)}
}

func (m *mediaConnection) prepare(ctx context.Context, dc int, open openDC) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.api != nil && m.dc == dc {
		return nil
	}
	if m.conn != nil {
		_ = m.conn.Close()
		m.conn, m.api = nil, nil
	}
	conn, err := open(ctx, dc, 1)
	if err != nil {
		return err
	}
	m.dc, m.conn, m.api = dc, conn, tg.NewClient(conn)
	return nil
}

func (m *mediaConnection) warm(ctx context.Context, dc int, timeout time.Duration, open openDC) {
	select {
	case m.busy <- struct{}{}:
	default:
		return
	}
	if m.api != nil {
		<-m.busy
		return
	}
	go func() {
		defer func() { <-m.busy }()
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		_ = m.prepare(ctx, dc, open)
	}()
}

func (m *mediaConnection) get(ctx context.Context, dc int, r *tg.UploadGetFileRequest, open openDC) (tg.UploadFileClass, error) {
	select {
	case m.busy <- struct{}{}:
		defer func() { <-m.busy }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := m.prepare(ctx, dc, open); err != nil {
		return nil, err
	}
	return m.api.UploadGetFile(ctx, r)
}
