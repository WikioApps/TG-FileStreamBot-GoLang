package bot

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"go.uber.org/zap"
)

func testWorkers(helpers int) *Workers {
	w := &Workers{slots: make([]workerSlot, helpers+1), dials: make(chan struct{}, 2), joined: make(chan struct{}, 1)}
	w.set(0, &StreamClient{Self: &tg.User{ID: 1, Username: "main"}}, "Online")
	return w
}

func TestHelperRecoveryUpdatesNewStreamsAndStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := testWorkers(2)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		drop := make(chan struct{})
		var attempts atomic.Int32
		helper := &StreamClient{Self: &tg.User{ID: 2, Username: "helper"}}
		other := &StreamClient{Self: &tg.User{ID: 3, Username: "other"}}
		w.set(2, other, "Online")
		before := w.Clients()
		go w.supervise(ctx, zap.NewNop(), 1, func(ctx context.Context, online func(*StreamClient)) error {
			attempt := attempts.Add(1)
			if attempt == 1 {
				return fmt.Errorf("migrate to dc: %w", context.DeadlineExceeded)
			}
			online(helper)
			if attempt == 2 {
				<-drop
				return errors.New("connection lost")
			}
			<-ctx.Done()
			return ctx.Err()
		})
		synctest.Wait()
		if attempts.Load() != 1 || w.Status()[1].State != "Retrying" || len(before) != 2 || before[1] != other {
			t.Fatal("migration failure disturbed healthy accounts")
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		after := w.Clients()
		if len(after) != 3 || after[1] != helper || after[2] != other || w.Status()[1].Username != "helper" || before[1] != other {
			t.Fatal("late helper did not join in configured order")
		}
		close(drop)
		synctest.Wait()
		if now := w.Clients(); len(now) != 2 || now[1] != other || after[1] != helper {
			t.Fatal("disconnect changed an in-flight stream's snapshot")
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if attempts.Load() != 3 || w.Status()[1].State != "Online" {
			t.Fatal("disconnected helper did not return")
		}
	})
}

func TestHelperRespectsFloodWaitAndRejectedCredentials(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := testWorkers(1)
		var attempts atomic.Int32
		go w.supervise(t.Context(), zap.NewNop(), 1, func(context.Context, func(*StreamClient)) error {
			attempt := attempts.Add(1)
			if attempt == 1 {
				return tgerr.New(420, "FLOOD_WAIT_75")
			}
			return tgerr.New(400, "ACCESS_TOKEN_INVALID")
		})
		synctest.Wait()
		time.Sleep(74 * time.Second)
		if attempts.Load() != 1 {
			t.Fatal("ignored Telegram flood wait")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		time.Sleep(10 * time.Minute)
		if attempts.Load() != 2 || w.Status()[1].State != "Check credentials" {
			t.Fatal("permanently rejected token was retried")
		}
	})
}

func TestParallelLoginBoundAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := testWorkers(3)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		entered := make(chan int, 3)
		release := make(chan struct{})
		for slot := 1; slot <= 3; slot++ {
			go w.supervise(ctx, zap.NewNop(), slot, func(ctx context.Context, online func(*StreamClient)) error {
				entered <- slot
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-release:
				}
				online(&StreamClient{Self: &tg.User{ID: int64(slot + 1)}})
				<-ctx.Done()
				return ctx.Err()
			})
		}
		synctest.Wait()
		if len(entered) != 2 || len(w.Clients()) != 1 {
			t.Fatal("login handshakes exceeded the cap or blocked the main account")
		}
		close(release)
		synctest.Wait()
		if len(entered) != 3 || len(w.Clients()) != 4 {
			t.Fatal("a successful login occupied a handshake slot")
		}
		cancel()
		synctest.Wait()
		if len(w.Clients()) != 1 || len(w.dials) != 0 {
			t.Fatal("helper sessions survived cancellation")
		}
	})
}

func TestDuplicateAndInvalidHelpersStayOffline(t *testing.T) {
	w := new(Workers)
	w.Start(t.Context(), zap.NewNop(), &StreamClient{Self: &tg.User{ID: 10, Username: "main"}}, []string{"10:duplicate", "invalid"})
	status := w.Status()
	if len(status) != 3 || status[1].State != "Duplicate token" || status[2].State != "Invalid token" || len(w.Clients()) != 1 {
		t.Fatalf("wrong initial status %+v", status)
	}
}
