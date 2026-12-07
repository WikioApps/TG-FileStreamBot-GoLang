package bot

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"github.com/gotd/td/tgtest"
	"github.com/gotd/td/tgtest/cluster"
	"github.com/gotd/td/transport"
	"go.uber.org/zap"
)

type slowHomeDC struct{ dcs.Resolver }

func (r slowHomeDC) Primary(ctx context.Context, dc int, list dcs.List) (transport.Conn, error) {
	if dc == 1 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(16 * time.Second): // Exceeds gotd's default 15s migration window.
		}
	}
	return r.Resolver.Primary(ctx, dc, list)
}

// Exercise real MTProto logins with one main and three helpers over loopback.
// Two helpers are redirected to a slow home DC. All sessions use SQLite.
func TestFourBotsLogInAcrossDCs(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	c := cluster.NewCluster(cluster.Options{})
	var redirects atomic.Int32
	c.Common().HandleFunc(tg.UsersGetUsersRequestTypeID, func(s *tgtest.Server, r *tgtest.Request) error {
		return s.SendErr(r, tgerr.New(401, "AUTH_KEY_UNREGISTERED"))
	})
	for _, dc := range []int{1, 2} {
		c.Dispatch(dc, fmt.Sprintf("dc%d", dc)).HandleFunc(tg.AuthImportBotAuthorizationRequestTypeID, func(s *tgtest.Server, r *tgtest.Request) error {
			var in tg.AuthImportBotAuthorizationRequest
			if err := in.Decode(r.Buf); err != nil {
				return err
			}
			id, err := botID(in.BotAuthToken)
			if err != nil {
				return err
			}
			if dc == 2 && id >= 42 {
				redirects.Add(1)
				return s.SendErr(r, tgerr.New(303, "USER_MIGRATE_1"))
			}
			return s.SendResult(r, &tg.AuthAuthorization{User: &tg.User{ID: id, Bot: true, Username: fmt.Sprintf("bot%d", id)}})
		})
	}

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	var group sync.WaitGroup
	done := make(chan error, 1)
	go func() { done <- c.Up(ctx) }()
	defer func() { cancel(); group.Wait(); <-done }()
	select {
	case <-c.Ready():
	case <-ctx.Done():
		t.Fatal("test DCs did not start")
	}
	w := &Workers{slots: make([]workerSlot, 4), dials: make(chan struct{}, 2), joined: make(chan struct{}, 1)}
	for slot := range 4 {
		a, err := openBotAccount(ctx, fmt.Sprintf("%d:test", 40+slot), true, slot != 0)
		if err != nil {
			t.Fatal(err)
		}
		a.opts.DCList, a.opts.Resolver, a.opts.PublicKeys = c.List(), slowHomeDC{c.Resolver()}, c.Keys()
		group.Add(1)
		go func() {
			defer group.Done()
			defer a.close()
			if slot == 0 {
				if err := a.run(ctx, func(client *StreamClient) { w.set(0, client, "Online") }); !errors.Is(err, context.Canceled) {
					t.Errorf("main connection: %v", err)
				}
				return
			}
			w.supervise(ctx, zap.NewNop(), slot, a.run)
		}()
		// Start the helpers only after the main account, as the service does.
		if slot == 0 {
			select {
			case <-w.joined:
			case <-ctx.Done():
				t.Fatal("main bot did not connect")
			}
		}
	}
	for len(w.Clients()) != 4 {
		select {
		case <-w.joined:
		case <-ctx.Done():
			t.Fatalf("accounts failed to join: %+v", w.Status())
		}
	}
	for i, client := range w.Clients() {
		wantDC := 2
		if i >= 2 {
			wantDC = 1
		}
		if client.Self.ID != int64(40+i) || client.Config().ThisDC != wantDC {
			t.Fatalf("unexpected account or home DC at slot %d", i)
		}
	}
	if redirects.Load() != 2 {
		t.Fatalf("expected two successful migrations, got %d redirect attempts", redirects.Load())
	}
}
