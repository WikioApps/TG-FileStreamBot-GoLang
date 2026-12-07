package bot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"EverythingSuckz/fsb/config"
	"github.com/celestix/gotgproto"
	"github.com/celestix/gotgproto/sessionMaker"
	"github.com/glebarez/sqlite"
	"go.uber.org/zap"
)

func botID(token string) (int64, error) {
	prefix, secret, ok := strings.Cut(token, ":")
	id, err := strconv.ParseInt(prefix, 10, 64)
	if !ok || secret == "" || err != nil || id <= 0 {
		return 0, errors.New("invalid bot token format")
	}
	return id, nil
}

func sessionOptions(id int64, onDisk bool) (*gotgproto.ClientOpts, error) {
	opts := &gotgproto.ClientOpts{DisableCopyright: true}
	if !onDisk {
		opts.Session = sessionMaker.SimpleSession()
		opts.InMemory = true
		return opts, nil
	}
	dir := filepath.Join(os.TempDir(), "sessions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create session directory: %w", err)
	}
	// An account keeps its own SQLite file even if helper tokens change order.
	path := filepath.Join(dir, fmt.Sprintf("bot-%d.session", id))
	opts.Session = sessionMaker.SqlSession(sqlite.Open(path))
	return opts, nil
}

func startBot(parent context.Context, token string, helper bool) (*gotgproto.Client, error) {
	id, err := botID(token)
	if err != nil {
		return nil, err
	}
	opts, err := sessionOptions(id, config.ValueOf.UseSessionFile)
	if err != nil {
		return nil, err
	}
	opts.NoUpdates = true // The main bot receives chat updates via the Bot API.
	timeout := 120 * time.Second
	if helper {
		opts.Middlewares = helperMiddleware()
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithCancelCause(parent)
	opts.Context = ctx
	timer := time.AfterFunc(timeout, func() { cancel(context.DeadlineExceeded) })
	client, err := gotgproto.NewClient(int(config.ValueOf.ApiID), config.ValueOf.ApiHash,
		gotgproto.ClientTypeBot(token), opts)
	if !timer.Stop() {
		return nil, context.DeadlineExceeded
	}
	if err != nil {
		cancel(err)
		return nil, err
	}
	if client.Self.ID != id {
		err := errors.New("session belongs to a different Telegram account")
		cancel(err)
		return nil, err
	}
	return client, nil
}

func StartClient(ctx context.Context, log *zap.Logger) (*gotgproto.Client, error) {
	client, err := startBot(ctx, config.ValueOf.BotToken, false)
	if err != nil {
		return nil, err
	}
	log.Info("Client started", zap.String("username", client.Self.Username))
	return client, nil
}
