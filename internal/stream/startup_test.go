package stream

import (
	"context"
	"io"
	"testing"
	"time"

	"EverythingSuckz/fsb/internal/types"
	"github.com/gotd/td/tg"
)

// Model one serialized foreign-DC connection per bot. The main bot resolves
// immediately and helpers resolve 6 ms later. Each data RPC takes 18 ms.
func BenchmarkColdPlayback(b *testing.B) {
	const size = 4 * maxBlockSize
	data := make([]byte, maxBlockSize)
	b.SetBytes(size)
	for range b.N {
		pool := NewPool(4, 8, time.Second, 3)
		sources := make([]*Source, 4)
		for i := range sources {
			conn := make(chan struct{}, 1)
			sources[i] = NewSource(func(ctx context.Context, _ int, _ *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
				select {
				case conn <- struct{}{}:
					defer func() { <-conn }()
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				time.Sleep(18 * time.Millisecond)
				return &tg.UploadFile{Bytes: data}, nil
			}, func(context.Context) (*types.File, error) {
				if i != 0 {
					time.Sleep(6 * time.Millisecond)
				}
				return testMeta(byte(i), 1, size), nil
			})
		}
		file, err := Resolve(b.Context(), sources, time.Second)
		if err != nil {
			b.Fatal(err)
		}
		reader, err := pool.Open(b.Context(), file, 0, size-1)
		if err != nil {
			b.Fatal(err)
		}
		n, err := io.Copy(io.Discard, reader)
		reader.Close()
		if err != nil || n != size {
			b.Fatalf("read %d: %v", n, err)
		}
	}
}
