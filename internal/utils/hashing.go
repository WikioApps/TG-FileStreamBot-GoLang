package utils

import (
	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/types"
	"github.com/gotd/td/tg"
)

func FileHash(file *types.File) string {
	size := file.FileSize
	if _, photo := file.Location.(*tg.InputPhotoFileLocation); photo {
		// Previously issued photo links used zero in the hash.
		size = 0
	}
	return (&types.HashableFileStruct{FileName: file.FileName, FileSize: size, MimeType: file.MimeType, FileID: file.ID}).Pack()
}

func GetShortHash(fullHash string) string {
	return fullHash[:config.ValueOf.HashLength]
}

func CheckHash(inputHash string, expectedHash string) bool {
	return inputHash == GetShortHash(expectedHash)
}
