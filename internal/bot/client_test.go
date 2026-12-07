package bot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/celestix/gotgproto/sessionMaker"
	"github.com/glebarez/sqlite"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/transport"
)

func TestSessionIsolation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Chdir("/")
	// Read the previous release's SQLite layout, then reload a newly written
	// key both on the same handle (a login retry) and after reopening.
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0700); err != nil {
		t.Fatal(err)
	}
	for i := int64(1); i <= 4; i++ {
		path := filepath.Join(dir, "sessions", fmt.Sprintf("bot-%d.session", i))
		peer, legacy, err := sessionMaker.NewSessionStorage(t.Context(), sessionMaker.SqlSession(sqlite.Open(path)), false)
		if err != nil {
			t.Fatal(err)
		}
		if err := legacy.StoreSession(t.Context(), []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
		db, _ := peer.SqlSession.DB()
		db.Close()
		token := fmt.Sprintf("%d:test", i)
		for attempt := 0; attempt < 2; attempt++ {
			a, err := openBotAccount(t.Context(), token, true, true)
			if err != nil {
				t.Fatal(err)
			}
			read := func(want byte) {
				t.Helper()
				b, err := a.opts.SessionStorage.LoadSession(t.Context())
				if err != nil || len(b) != 1 || b[0] != want {
					t.Fatalf("bot %d: read %x, want %x, error %v", i, b, want, err)
				}
			}
			if attempt == 0 {
				read(byte(i))
				if err := a.opts.SessionStorage.StoreSession(t.Context(), []byte{byte(i + 10)}); err != nil {
					t.Fatal(err)
				}
			}
			read(byte(i + 10))
			a.close()
		}
	}
	paths, err := filepath.Glob(filepath.Join(dir, "sessions", "*.session"))
	if err != nil || len(paths) != 4 {
		t.Fatalf("session paths %v: %v", paths, err)
	}
	memory := t.TempDir()
	t.Setenv("TMPDIR", memory)
	a, err := openBotAccount(t.Context(), "5:test", false, true)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if _, ok := a.opts.SessionStorage.(*session.StorageMemory); !ok || a.peers.SqlSession != nil {
		t.Fatal("expected in-memory session and peers")
	}
	files, err := os.ReadDir(memory)
	if err != nil || len(files) != 0 {
		t.Fatalf("unexpected session files %v: %v", files, err)
	}
}

type stalledDC struct{ dcs.Resolver }

func (stalledDC) Primary(ctx context.Context, _ int, _ dcs.List) (transport.Conn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestUnreachableDCReleasesLoginAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, err := openBotAccount(t.Context(), "5:test", false, true)
		if err != nil {
			t.Fatal(err)
		}
		defer a.close()
		a.opts.Resolver = stalledDC{}
		if a.opts.MigrationTimeout <= 30*time.Second || a.opts.MigrationTimeout >= loginTimeout {
			t.Fatalf("unexpected migration and login deadlines %s, %s", a.opts.MigrationTimeout, loginTimeout)
		}
		start := time.Now()
		err = a.run(t.Context(), func(*StreamClient) { t.Error("unconnected account went online") })
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != loginTimeout {
			t.Fatalf("login returned %v after %s", err, time.Since(start))
		}
	})
}
