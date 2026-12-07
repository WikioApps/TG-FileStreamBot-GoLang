package bot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"EverythingSuckz/fsb/config"
	"github.com/celestix/gotgproto/storage"
	"github.com/glebarez/sqlite"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
)

const (
	migrationTimeout = 90 * time.Second
	loginTimeout     = 3 * time.Minute
)

var errWrongAccount = errors.New("session belongs to a different Telegram account")

func botID(token string) (int64, error) {
	prefix, secret, ok := strings.Cut(token, ":")
	id, err := strconv.ParseInt(prefix, 10, 64)
	if !ok || secret == "" || err != nil || id <= 0 {
		return 0, errors.New("invalid bot token format")
	}
	return id, nil
}

// SQLite uses the same versioned rows as existing gotgproto .session files.
// Read the current row on each connection attempt, including after a DC change.
type sqliteSession struct{ db *sql.DB }

func (s sqliteSession) LoadSession(ctx context.Context) ([]byte, error) {
	var b []byte
	err := s.db.QueryRowContext(ctx, "SELECT data FROM sessions WHERE version = ?", storage.LatestVersion).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, session.ErrNotFound
	}
	return b, err
}

func (s sqliteSession) StoreSession(ctx context.Context, b []byte) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO sessions(version,data) VALUES(?,?) ON CONFLICT(version) DO UPDATE SET data=excluded.data", storage.LatestVersion, b)
	return err
}

type botAccount struct {
	id    int64
	token string
	peers *storage.PeerStorage
	opts  telegram.Options
}

func openBotAccount(ctx context.Context, token string, onDisk, helper bool) (*botAccount, error) {
	id, err := botID(token)
	if err != nil {
		return nil, err
	}
	peers, store, err := openAccountStorage(ctx, id, onDisk)
	if err != nil {
		return nil, err
	}
	opts := telegram.Options{SessionStorage: store, NoUpdates: true, MigrationTimeout: migrationTimeout}
	if helper {
		opts.Middlewares = helperMiddleware()
	}
	return &botAccount{id: id, token: token, peers: peers, opts: opts}, nil
}

func openAccountStorage(ctx context.Context, id int64, onDisk bool) (*storage.PeerStorage, session.Storage, error) {
	if !onDisk {
		return storage.NewPeerStorage(nil, true), &session.StorageMemory{}, nil
	}
	dir := filepath.Join(os.TempDir(), "sessions")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, fmt.Errorf("create session directory: %w", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("bot-%d.session", id))
	db, err := sql.Open(sqlite.DriverName, path)
	if err != nil {
		return nil, nil, err
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("open bot session: %w", err)
	}
	peers := storage.NewPeerStorage(&sqlite.Dialector{Conn: db}, false)
	db.SetMaxOpenConns(1)
	return peers, sqliteSession{db}, nil
}

func (a *botAccount) close() {
	if s, ok := a.opts.SessionStorage.(sqliteSession); ok {
		_ = s.db.Close()
	}
}

func (a *botAccount) run(ctx context.Context, online func(*StreamClient)) error {
	mt := telegram.NewClient(int(config.ValueOf.ApiID), config.ValueOf.ApiHash, a.opts)
	// Bound the initial TCP dial, auth exchange and migration together. A successful
	// login turns off this timer so it cannot interrupt a long download later.
	life, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(loginTimeout, func() { cancel(context.DeadlineExceeded) })
	defer timer.Stop()
	err := mt.Run(life, func(live context.Context) error {
		status, err := mt.Auth().Status(live)
		if err != nil {
			return err
		}
		self := status.User
		if !status.Authorized {
			auth, err := mt.Auth().Bot(live, a.token)
			if err != nil {
				return err
			}
			self, _ = auth.User.(*tg.User)
		}
		if self == nil || self.ID != a.id || !self.Bot {
			return errWrongAccount
		}
		if !timer.Stop() {
			return context.DeadlineExceeded
		}
		if err := live.Err(); err != nil {
			return err
		}
		online(&StreamClient{Client: mt, Self: self, peers: a.peers, media: newMediaConnection()})
		<-live.Done()
		return live.Err()
	})
	if cause := context.Cause(life); cause != nil {
		return cause
	}
	if err == nil {
		return errors.New("Telegram connection closed")
	}
	return err
}

// RunMain owns the main account's session and connection for the service lifetime.
func RunMain(ctx context.Context, online func(*StreamClient)) error {
	account, err := openBotAccount(ctx, config.ValueOf.BotToken, config.ValueOf.UseSessionFile, false)
	if err != nil {
		return err
	}
	defer account.close()
	return account.run(ctx, online)
}
