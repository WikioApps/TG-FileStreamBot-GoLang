package utils

import (
	"testing"

	"EverythingSuckz/fsb/internal/types"
	"github.com/gotd/td/tg"
)

func TestFindForwardedMessage(t *testing.T) {
	message := &tg.Message{ID: 52, PeerID: &tg.PeerChannel{ChannelID: 8}}
	updates := []tg.UpdateClass{
		&tg.UpdateNewChannelMessage{Message: &tg.Message{ID: 3}},
		&tg.UpdateNewChannelMessage{Message: message},
		&tg.UpdateMessageID{ID: 52, RandomID: 42},
	}
	got, err := forwardedMessage(&tg.UpdatesCombined{Updates: updates}, 8, 42)
	if err != nil || got != message {
		t.Fatalf("wrong forwarded message: %v", err)
	}
}

func TestProgressivePhotoKeepsOldLink(t *testing.T) {
	photo := &tg.Photo{ID: 99, DCID: 4, AccessHash: 101, FileReference: []byte{13}, Sizes: []tg.PhotoSizeClass{
		&tg.PhotoSizeProgressive{Type: "w", Sizes: []int{100, 2 << 20}},
	}}
	file, err := FileFromMedia(&tg.MessageMediaPhoto{Photo: photo})
	if err != nil || file.FileSize != 2<<20 || file.DCID != 4 {
		t.Fatalf("photo: %v %v", file, err)
	}
	old := types.HashableFileStruct{FileName: "photo_99.jpg", MimeType: "image/jpeg", FileID: 99}
	if FileHash(file) != old.Pack() {
		t.Fatal("previously issued photo URL changed")
	}
}
