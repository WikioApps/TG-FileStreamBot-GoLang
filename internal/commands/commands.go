package commands

import (
	"reflect"
	"slices"

	"EverythingSuckz/fsb/config"
	"github.com/celestix/gotgproto/dispatcher"
	"github.com/celestix/gotgproto/ext"
	"github.com/gotd/td/tg"
	"go.uber.org/zap"
)

type command struct {
	log *zap.Logger
}

func Load(log *zap.Logger, dispatcher dispatcher.Dispatcher) {
	log = log.Named("commands")
	defer log.Info("Initialized all command handlers")
	Type := reflect.TypeOf(&command{log})
	Value := reflect.ValueOf(&command{log})
	for i := 0; i < Type.NumMethod(); i++ {
		Type.Method(i).Func.Call([]reflect.Value{Value, reflect.ValueOf(dispatcher)})
	}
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
