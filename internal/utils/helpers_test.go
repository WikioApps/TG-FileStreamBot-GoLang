package utils

import (
	"testing"

	"EverythingSuckz/fsb/internal/types"
	"github.com/gotd/td/tg"
)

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
