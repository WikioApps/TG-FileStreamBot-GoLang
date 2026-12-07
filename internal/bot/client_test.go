package bot

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/celestix/gotgproto/sessionMaker"
	"github.com/gotd/td/session"
)

func TestSessionIsolation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	t.Chdir("/")
	for i := int64(1); i <= 4; i++ {
		opts, err := sessionOptions(i, true)
		if err != nil {
			t.Fatal(err)
		}
		peer, store, err := sessionMaker.NewSessionStorage(t.Context(), opts.Session, opts.InMemory)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.StoreSession(t.Context(), []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
		db, err := peer.SqlSession.DB()
		if err != nil {
			t.Fatal(err)
		}
		db.Close()
	}
	paths, err := filepath.Glob(filepath.Join(dir, "sessions", "*.session"))
	if err != nil || len(paths) != 4 {
		t.Fatalf("session paths %v: %v", paths, err)
	}
	for i := int64(1); i <= 4; i++ {
		opts, _ := sessionOptions(i, true)
		peer, store, err := sessionMaker.NewSessionStorage(t.Context(), opts.Session, opts.InMemory)
		if err != nil {
			t.Fatal(err)
		}
		data, err := store.LoadSession(t.Context())
		if err != nil || len(data) != 1 || data[0] != byte(i) {
			t.Fatalf("wrong session for %d: %x, %v", i, data, err)
		}
		db, _ := peer.SqlSession.DB()
		db.Close()
	}
	memory := t.TempDir()
	t.Setenv("TMPDIR", memory)
	opts, err := sessionOptions(5, false)
	if err != nil {
		t.Fatal(err)
	}
	peer, store, err := sessionMaker.NewSessionStorage(t.Context(), opts.Session, opts.InMemory)
	if _, ok := store.(*session.StorageMemory); err != nil || !ok || peer.SqlSession != nil {
		t.Fatalf("in-memory session: %v", err)
	}
	files, err := os.ReadDir(memory)
	if err != nil || len(files) != 0 {
		t.Fatalf("unexpected session files %v: %v", files, err)
	}
}
