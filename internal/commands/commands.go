package commands

import (
	"slices"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/types"
	"github.com/celestix/gotgproto/dispatcher"
	"github.com/celestix/gotgproto/ext"
	"github.com/gotd/td/tg"
	"go.uber.org/zap"
)

type command struct {
	log    *zap.Logger
	onFile func(*types.File)
}

func Load(log *zap.Logger, dispatcher dispatcher.Dispatcher, onFile func(*types.File)) {
	cmd := command{log: log.Named("commands"), onFile: onFile}
	cmd.LoadStart(dispatcher)
	cmd.LoadStream(dispatcher)
}

func authorizedSender(ctx *ext.Context, u *ext.Update) (int64, bool) {
	m := u.EffectiveMessage
	if m == nil || m.Message == nil || m.Out {
		return 0, false
	}
	peer, ok := m.PeerID.(*tg.PeerUser)
	if !ok {
		return 0, false
	}
	if !slices.Contains(config.ValueOf.AllowedUsers, peer.UserID) {
		ctx.Reply(u, ext.ReplyTextString("You are not allowed to use this bot."), nil)
		return 0, false
	}
	return peer.UserID, true
}
