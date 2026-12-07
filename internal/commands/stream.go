package commands

import (
	"context"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/types"
	"go.uber.org/zap"
)

// Run owns the main token's chat update stream. Helpers only read MTProto media.
func Run(ctx context.Context, log *zap.Logger, main *bot.StreamClient, status Status, onFile func(*types.File), ready func()) {
	api := newAPI(config.ValueOf.BotToken)
	m := newCommands(api, log, main.Self.Username, status, publisher(api, main.File, onFile))
	m.poll(ctx, api, ready)
}

func publisher(api *botAPI, read func(context.Context, int) (*types.File, error), onFile func(*types.File)) func(context.Context, int64, int, int) (fileLink, error) {
	return func(ctx context.Context, chat int64, source, id int) (fileLink, error) {
		if id == 0 {
			var err error
			id, err = api.forward(ctx, chat, source, config.ValueOf.LogChannelID)
			if err != nil {
				return fileLink{}, err
			}
		}
		ctx, cancel := context.WithTimeout(ctx, time.Duration(config.ValueOf.StreamTimeoutSec)*time.Second)
		defer cancel()
		f, err := read(ctx, id)
		if err != nil {
			return fileLink{sourceID: source, logID: id}, err
		}
		onFile(f)
		return newFileLink(source, id, f), nil
	}
}
