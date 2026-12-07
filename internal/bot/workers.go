package bot

import (
	"context"
	"sync"

	"EverythingSuckz/fsb/config"
	"github.com/celestix/gotgproto"
	"go.uber.org/zap"
)

// Published once during startup, before the HTTP server admits media requests.
var clients []*StreamClient

func GetAllClients() []*StreamClient { return clients }

func StartWorkers(ctx context.Context, log *zap.Logger, main *gotgproto.Client) {
	log = log.Named("Workers")
	tokens := config.ValueOf.MultiTokens
	helpers := make([]*gotgproto.Client, len(tokens))
	seen := map[int64]bool{main.Self.ID: true}
	var wg sync.WaitGroup
	for i, token := range tokens {
		id, err := botID(token)
		if err != nil {
			log.Warn("Invalid helper token", zap.Int("helper", i+1))
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		wg.Add(1)
		go func() {
			defer wg.Done()
			client, err := startBot(ctx, token, true)
			if err != nil {
				log.Error("Failed to start helper", zap.Int64("botID", id), zap.Error(err))
				return
			}
			helpers[i] = client
		}()
	}
	wg.Wait()
	clients = []*StreamClient{newStreamClient(main)}
	for _, helper := range helpers {
		if helper != nil {
			clients = append(clients, newStreamClient(helper))
		}
	}
	log.Info("Streaming bots ready", zap.Int("total", len(clients)))
}
