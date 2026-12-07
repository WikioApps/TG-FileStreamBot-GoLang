package commands

import (
	"context"
	"errors"
	"testing"

	"EverythingSuckz/fsb/config"
	"github.com/celestix/gotgproto/dispatcher"
	"github.com/celestix/gotgproto/ext"
	"github.com/celestix/gotgproto/storage"
	"github.com/celestix/gotgproto/types"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/tg"
)

func TestOnlyAdminCanSubmit(t *testing.T) {
	prev := config.ValueOf.AllowedUsers
	config.ValueOf.AllowedUsers = []int64{41}
	defer func() { config.ValueOf.AllowedUsers = prev }()
	users := []int64{41, 42}
	entities := &tg.Entities{Users: map[int64]*tg.User{}}
	peers := storage.NewPeerStorage(nil, true)
	for _, id := range users {
		entities.Users[id] = &tg.User{ID: id, AccessHash: id}
		peers.AddPeer(id, id, storage.TypeUser, "")
	}
	var denials int
	raw := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, _ bin.Decoder) error {
		req, ok := in.(*tg.MessagesSendMessageRequest)
		if !ok || req.Message != "You are not allowed to use this bot." {
			t.Errorf("unexpected Telegram operation %T", in)
		} else {
			denials++
		}
		return errors.New("end of simulated reply")
	}))
	ctx := ext.NewContext(t.Context(), raw, peers, &tg.User{ID: 100}, message.NewSender(raw), entities, false)
	m := &tg.Message{ID: 12, PeerID: &tg.PeerUser{UserID: 42}, Media: &tg.MessageMediaDocument{}, FwdFrom: tg.MessageFwdHeader{FromID: &tg.PeerUser{UserID: 41}}}
	u := &ext.Update{EffectiveMessage: types.ConstructMessage(m), Entities: entities, UpdateClass: &tg.UpdateNewMessage{Message: m}}
	if err := sendLink(ctx, u); err != dispatcher.EndGroups || denials != 1 {
		t.Fatalf("non-admin submitted a file: %v", err)
	}
	m.PeerID = &tg.PeerChannel{ChannelID: 41}
	if _, ok := authorizedSender(ctx, u); ok {
		t.Fatal("channel accepted as admin")
	}
	m.PeerID = &tg.PeerUser{UserID: 41}
	if id, ok := authorizedSender(ctx, u); !ok || id != 41 {
		t.Fatal("admin private message was rejected")
	}
}
