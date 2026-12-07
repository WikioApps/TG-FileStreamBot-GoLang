package commands

import (
	"context"
	"errors"
	"strings"
	"testing"

	"EverythingSuckz/fsb/config"
	mediaTypes "EverythingSuckz/fsb/internal/types"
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
	if err := (&command{}).sendLink(ctx, u); err != dispatcher.EndGroups || denials != 1 {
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

func TestAdminForwardGetsBothLinksWithoutRetransmittingMedia(t *testing.T) {
	cfg := *config.ValueOf
	t.Cleanup(func() { *config.ValueOf = cfg })
	config.ValueOf.AllowedUsers = []int64{41}
	config.ValueOf.LogChannelID = 18
	config.ValueOf.HashLength = 6
	config.ValueOf.Host = "https://stream.example"
	peers := storage.NewPeerStorage(nil, true)
	peers.AddPeer(41, 41, storage.TypeUser, "")
	peers.AddPeer(18, 18, storage.TypeChannel, "")
	entities := &tg.Entities{Users: map[int64]*tg.User{41: {ID: 41, AccessHash: 41}}}
	doc := &tg.MessageMediaDocument{Document: &tg.Document{
		ID: 524, DCID: 4, FileReference: []byte{1, 2, 3}, Size: 4 << 30, MimeType: "video/mp4",
		Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "film.mp4"}},
	}}
	var forwards, replies, primes int
	raw := tg.NewClient(telegram.InvokeFunc(func(_ context.Context, in bin.Encoder, out bin.Decoder) error {
		switch req := in.(type) {
		case *tg.MessagesForwardMessagesRequest:
			forwards++
			if req.ToPeer.(*tg.InputPeerChannel).ChannelID != 18 || len(req.ID) != 1 || req.ID[0] != 12 {
				t.Fatal("wrong source message or destination channel")
			}
			out.(*tg.UpdatesBox).Updates = &tg.Updates{Updates: []tg.UpdateClass{
				&tg.UpdateMessageID{ID: 65, RandomID: req.RandomID[0]},
				&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 65, PeerID: &tg.PeerChannel{ChannelID: 18}, Media: doc}},
			}}
		case *tg.MessagesSendMessageRequest:
			replies++
			if !req.NoWebpage || !strings.HasPrefix(req.Message, "https://stream.example/stream/65?hash=") {
				t.Fatalf("unexpected link reply %q", req.Message)
			}
			buttons := req.ReplyMarkup.(*tg.ReplyInlineMarkup).Rows[0].Buttons
			if len(buttons) != 2 || buttons[0].(*tg.KeyboardButtonURL).URL != req.Message+"&d=true" || buttons[1].(*tg.KeyboardButtonURL).URL != req.Message {
				t.Fatal("missing playback or DDL button")
			}
			out.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 13}
		default:
			t.Fatalf("unexpected Telegram operation %T", in)
		}
		return nil
	}))
	ctx := ext.NewContext(t.Context(), raw, peers, &tg.User{ID: 100}, message.NewSender(raw), entities, false)
	msg := &tg.Message{ID: 12, PeerID: &tg.PeerUser{UserID: 41}, Media: doc}
	u := &ext.Update{EffectiveMessage: types.ConstructMessage(msg), Entities: entities, UpdateClass: &tg.UpdateNewMessage{Message: msg}}
	cmd := command{onFile: func(f *mediaTypes.File) {
		primes++
		if f.ID != 524 || f.FileSize != 4<<30 || f.DCID != 4 {
			t.Fatal("wrong media was primed")
		}
	}}
	if err := cmd.sendLink(ctx, u); err != dispatcher.EndGroups || forwards != 1 || replies != 1 || primes != 1 {
		t.Fatalf("forward %d, reply %d, prime %d: %v", forwards, replies, primes, err)
	}
}
