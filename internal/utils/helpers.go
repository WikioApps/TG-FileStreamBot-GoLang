package utils

import (
	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/types"
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"

	"github.com/celestix/gotgproto"
	"github.com/celestix/gotgproto/ext"
	"github.com/celestix/gotgproto/storage"
	"github.com/gotd/td/tg"
	"go.uber.org/zap"
)

// IsClientDisconnectError checks if the error is due to client disconnecting
// e.g. user seeking in video, stopping playback, or network issues on client side
func IsClientDisconnectError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	return strings.Contains(errStr, "connection was aborted") ||
		strings.Contains(errStr, "connection reset by peer") ||
		strings.Contains(errStr, "broken pipe") ||
		strings.Contains(errStr, "forcibly closed")
}

// telegram helper functions
// TODO: move these to a separate package if they grow too large

func GetTGMessage(ctx context.Context, client *gotgproto.Client, messageID int) (*tg.Message, error) {
	inputMessageID := tg.InputMessageClass(&tg.InputMessageID{ID: messageID})
	channel, err := GetLogChannelPeer(ctx, client.API(), client.PeerStorage)
	if err != nil {
		return nil, err
	}
	messageRequest := tg.ChannelsGetMessagesRequest{Channel: channel, ID: []tg.InputMessageClass{inputMessageID}}
	res, err := client.API().ChannelsGetMessages(ctx, &messageRequest)
	if err != nil {
		return nil, err
	}
	changed, ok := res.AsModified()
	if !ok || len(changed.GetMessages()) == 0 {
		return nil, errors.New("file message is unavailable")
	}
	message, ok := changed.GetMessages()[0].(*tg.Message)
	if !ok || message.ID != messageID {
		return nil, errors.New("file message was deleted")
	}
	return message, nil
}

func FileFromMedia(media tg.MessageMediaClass) (*types.File, error) {
	switch media := media.(type) {
	case *tg.MessageMediaDocument:
		if media.Document == nil {
			return nil, errors.New("message has no document")
		}
		document, ok := media.Document.AsNotEmpty()
		if !ok {
			return nil, fmt.Errorf("unexpected type %T", media)
		}
		var fileName string
		for _, attribute := range document.Attributes {
			if name, ok := attribute.(*tg.DocumentAttributeFilename); ok {
				fileName = name.FileName
				break
			}
		}
		return &types.File{
			DCID:     document.DCID,
			Location: document.AsInputDocumentFileLocation(),
			FileSize: document.Size,
			FileName: fileName,
			MimeType: document.MimeType,
			ID:       document.ID,
		}, nil
	case *tg.MessageMediaPhoto:
		if media.Photo == nil {
			return nil, errors.New("message has no photo")
		}
		photo, ok := media.Photo.AsNotEmpty()
		if !ok {
			return nil, fmt.Errorf("unexpected type %T", media)
		}
		for i := len(photo.Sizes) - 1; i >= 0; i-- {
			var size int
			thumb := photo.Sizes[i]
			switch s := thumb.(type) {
			case *tg.PhotoSize:
				size = s.Size
			case *tg.PhotoSizeProgressive:
				if len(s.Sizes) > 0 {
					size = s.Sizes[len(s.Sizes)-1]
				}
			case *tg.PhotoCachedSize:
				size = len(s.Bytes)
			}
			if size > 0 {
				return &types.File{
					DCID: photo.DCID,
					Location: &tg.InputPhotoFileLocation{
						ID: photo.ID, AccessHash: photo.AccessHash,
						FileReference: photo.FileReference, ThumbSize: thumb.GetType(),
					},
					FileSize: int64(size), FileName: fmt.Sprintf("photo_%d.jpg", photo.ID),
					MimeType: "image/jpeg", ID: photo.ID,
				}, nil
			}
		}
		return nil, errors.New("photo has no downloadable size")
	}
	return nil, fmt.Errorf("unexpected type %T", media)
}

func FileFromMessage(ctx context.Context, client *gotgproto.Client, messageID int) (*types.File, error) {
	log := Logger.Named("GetMessageMedia")
	log.Debug("Fetching fresh file properties from message ID", zap.Int("messageID", messageID), zap.Int64("clientID", client.Self.ID))
	message, err := GetTGMessage(ctx, client, messageID)
	if err != nil {
		return nil, err
	}
	return FileFromMedia(message.Media)
}

func GetLogChannelPeer(ctx context.Context, api *tg.Client, peerStorage *storage.PeerStorage) (*tg.InputChannel, error) {
	cachedInputPeer := peerStorage.GetInputPeerById(config.ValueOf.LogChannelID)

	switch peer := cachedInputPeer.(type) {
	case *tg.InputPeerEmpty:
		break
	case *tg.InputPeerChannel:
		return &tg.InputChannel{
			ChannelID:  peer.ChannelID,
			AccessHash: peer.AccessHash,
		}, nil
	default:
		return nil, errors.New("unexpected type of input peer")
	}
	inputChannel := &tg.InputChannel{
		ChannelID: config.ValueOf.LogChannelID,
	}
	channels, err := api.ChannelsGetChannels(ctx, []tg.InputChannelClass{inputChannel})
	if err != nil {
		return nil, err
	}
	if len(channels.GetChats()) == 0 {
		return nil, errors.New("no channels found")
	}
	channel, ok := channels.GetChats()[0].(*tg.Channel)
	if !ok {
		return nil, errors.New("type assertion to *tg.Channel failed")
	}
	// Bruh, I literally have to call library internal functions at this point
	peerStorage.AddPeer(channel.GetID(), channel.AccessHash, storage.TypeChannel, "")
	return channel.AsInput(), nil
}

func ForwardToLog(ctx *ext.Context, fromChatID int64, messageID int) (*tg.Message, error) {
	fromPeer := ctx.PeerStorage.GetInputPeerById(fromChatID)
	if fromPeer.Zero() {
		return nil, fmt.Errorf("unknown private chat %d", fromChatID)
	}
	toPeer, err := GetLogChannelPeer(ctx, ctx.Raw, ctx.PeerStorage)
	if err != nil {
		return nil, err
	}
	randomID := rand.Int63()
	update, err := ctx.Raw.MessagesForwardMessages(ctx, &tg.MessagesForwardMessagesRequest{
		RandomID: []int64{randomID},
		FromPeer: fromPeer,
		ID:       []int{messageID},
		ToPeer:   &tg.InputPeerChannel{ChannelID: toPeer.ChannelID, AccessHash: toPeer.AccessHash},
	})
	if err != nil {
		return nil, err
	}
	return forwardedMessage(update, toPeer.ChannelID, randomID)
}

func forwardedMessage(response tg.UpdatesClass, channel, randomID int64) (*tg.Message, error) {
	batch, ok := response.(interface{ GetUpdates() []tg.UpdateClass })
	if !ok {
		return nil, fmt.Errorf("unexpected forward response %T", response)
	}
	var id int
	for _, update := range batch.GetUpdates() {
		if mapping, ok := update.(*tg.UpdateMessageID); ok && mapping.RandomID == randomID {
			id = mapping.ID
			break
		}
	}
	for _, update := range batch.GetUpdates() {
		if entry, ok := update.(*tg.UpdateNewChannelMessage); ok {
			if msg, ok := entry.Message.(*tg.Message); ok && msg.ID == id {
				if peer, ok := msg.PeerID.(*tg.PeerChannel); ok && peer.ChannelID == channel {
					return msg, nil
				}
			}
		}
	}
	return nil, errors.New("Telegram did not return the forwarded log message")
}
