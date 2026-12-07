package bot

import (
	"context"
	"errors"
	"sync"
	"time"

	"EverythingSuckz/fsb/config"
	"github.com/gotd/td/tgerr"
	"go.uber.org/zap"
)

type AccountStatus struct{ Username, State string }

type workerSlot struct {
	client *StreamClient
	state  string
}

// Workers retains configured token order. Every request gets its own snapshot
// so an account joining or reconnecting cannot change an in-flight rotation.
type Workers struct {
	mu     sync.RWMutex
	slots  []workerSlot
	dials  chan struct{}
	joined chan struct{}
}

func (w *Workers) Clients() []*StreamClient {
	w.mu.RLock()
	defer w.mu.RUnlock()
	clients := make([]*StreamClient, 0, len(w.slots))
	for _, s := range w.slots {
		if s.client != nil {
			clients = append(clients, s.client)
		}
	}
	return clients
}

func (w *Workers) Status() []AccountStatus {
	w.mu.RLock()
	defer w.mu.RUnlock()
	snapshot := make([]AccountStatus, len(w.slots))
	for i, s := range w.slots {
		snapshot[i].State = s.state
		if s.client != nil {
			snapshot[i].Username = s.client.Self.Username
		}
	}
	return snapshot
}

func (w *Workers) set(slot int, client *StreamClient, state string) {
	w.mu.Lock()
	w.slots[slot] = workerSlot{client, state}
	w.mu.Unlock()
	if client != nil {
		select {
		case w.joined <- struct{}{}:
		default:
		}
	}
}

func (w *Workers) Start(ctx context.Context, log *zap.Logger, main *StreamClient, tokens []string) {
	log = log.Named("Workers")
	slots := make([]workerSlot, 1+len(tokens))
	seen := map[int64]bool{main.Self.ID: true}
	for i, token := range tokens {
		id, err := botID(token)
		switch {
		case err != nil:
			slots[i+1].state = "Invalid token"
		case seen[id]:
			slots[i+1].state = "Duplicate token"
		default:
			seen[id] = true
			slots[i+1].state = "Connecting"
			continue
		}
		log.Warn("Skipping helper", zap.Int("helper", i+1), zap.String("reason", slots[i+1].state))
	}
	w.mu.Lock()
	w.slots = slots
	w.dials = make(chan struct{}, 2)
	w.joined = make(chan struct{}, 1)
	w.mu.Unlock()
	w.set(0, main, "Online")
	for i, token := range tokens {
		if slots[i+1].state == "Connecting" {
			go w.runHelper(ctx, log.With(zap.Int("helper", i+1)), i+1, token)
		}
	}
}

func (w *Workers) runHelper(ctx context.Context, log *zap.Logger, slot int, token string) {
	account, err := openBotAccount(ctx, token, config.ValueOf.UseSessionFile, true)
	if err != nil {
		w.set(slot, nil, "Session error")
		log.Error("Could not open helper session", zap.String("reason", err.Error()))
		return
	}
	defer account.close()
	w.supervise(ctx, log.With(zap.Int64("botID", account.id)), slot, account.run)
}

// run calls online once after authentication and returns when its connection has
// closed. Release the handshake slot as soon as the helper can serve traffic.
func (w *Workers) supervise(ctx context.Context, log *zap.Logger, slot int, run func(context.Context, func(*StreamClient)) error) {
	const firstRetry = 5 * time.Second
	delay := firstRetry
	for ctx.Err() == nil {
		select {
		case w.dials <- struct{}{}:
		case <-ctx.Done():
			return
		}
		w.set(slot, nil, "Connecting")
		started := false
		err := run(ctx, func(c *StreamClient) {
			started = true
			w.set(slot, c, "Online")
			<-w.dials
			log.Info("Helper online", zap.String("username", c.Self.Username), zap.Int("accounts", len(w.Clients())))
		})
		if started {
			delay = firstRetry
		} else {
			<-w.dials
		}
		if ctx.Err() != nil {
			w.set(slot, nil, "Stopped")
			return
		}
		if errors.Is(err, errWrongAccount) || tgerr.Is(err, "ACCESS_TOKEN_INVALID", "ACCESS_TOKEN_EXPIRED", "API_ID_INVALID", "API_ID_PUBLISHED_FLOOD", "USER_DEACTIVATED", "USER_DEACTIVATED_BAN") {
			w.set(slot, nil, "Check credentials")
			log.Error("Helper authentication rejected", zap.String("reason", err.Error()))
			return
		}
		w.set(slot, nil, "Retrying")
		wait := delay
		if hold, ok := tgerr.AsFloodWait(err); ok {
			wait = max(wait, hold)
		}
		log.Warn("Helper reconnect scheduled", zap.String("reason", err.Error()), zap.Duration("retryIn", wait))
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		delay = min(2*time.Minute, delay*2)
	}
}
