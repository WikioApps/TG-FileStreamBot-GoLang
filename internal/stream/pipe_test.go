package stream

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"EverythingSuckz/fsb/internal/types"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type fakeRPC func(context.Context, *tg.UploadGetFileRequest) (tg.UploadFileClass, error)

func (f fakeRPC) get(ctx context.Context, _ int, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
	return f(ctx, r)
}

func testMeta(bot, generation byte, size int64) *types.File {
	return &types.File{ID: 99, FileSize: size, Location: &tg.InputDocumentFileLocation{
		ID: 99, AccessHash: int64(bot), FileReference: []byte{bot, generation},
	}}
}

type fetchFunc func(context.Context, int, *tg.UploadGetFileRequest) (tg.UploadFileClass, error)

func prepare(t *testing.T, n int, size int64, fetch fetchFunc) *File {
	t.Helper()
	sources := make([]*Source, n)
	for i := range sources {
		var generation atomic.Int32
		api := fakeRPC(func(ctx context.Context, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
			loc := r.Location.(*tg.InputDocumentFileLocation)
			if int(loc.FileReference[0]) != i || loc.AccessHash != int64(i) {
				return nil, errors.New("reference belongs to a different bot")
			}
			return fetch(ctx, i, r)
		})
		sources[i] = NewSource(api.get, func(context.Context) (*types.File, error) {
			return testMeta(byte(i), byte(generation.Add(1)), size), nil
		})
	}
	file, err := Resolve(t.Context(), sources, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range sources {
		<-s.ready
	}
	return file
}

func TestContinuousWindowAndOrder(t *testing.T) {
	const size = 18 * maxBlockSize
	unblock := make(chan struct{})
	started := make(chan int, 18)
	owners := make([]int, 18)
	file := prepare(t, 4, size, func(ctx context.Context, bot int, req *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
		n := int(req.Offset / maxBlockSize)
		owners[n] = bot
		started <- n
		if n == 0 {
			select {
			case <-unblock:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &tg.UploadFile{Bytes: bytes.Repeat([]byte{byte(n)}, req.Limit)}, nil
	})
	pool := NewPool(4, 8, 10*time.Second, 3)
	reader, err := pool.Open(t.Context(), file, 123, size-234)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for range 8 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("a slow first block stopped the rolling prefetch")
		}
	}
	if len(pool.buffers) != 8 {
		t.Fatalf("expected a full window, got %d", len(pool.buffers))
	}
	select {
	case n := <-started:
		t.Fatalf("fetched block %d beyond the window without a reader", n)
	default:
	}
	close(unblock)
	for n := range 18 {
		want := maxBlockSize
		if n == 0 {
			want -= 123
		}
		if n == 17 {
			want -= 233
		}
		buf := make([]byte, want)
		if _, err := io.ReadFull(reader, buf); err != nil || bytes.Count(buf, []byte{byte(n)}) != want {
			t.Fatalf("block %d length/order: %v", n, err)
		}
		if owners[n] != (file.first+n)%4 {
			t.Fatalf("block %d was assigned to bot %d", n, owners[n])
		}
	}
	if _, err := reader.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal(err)
	}
}

func TestRetriesRotateAndRenewEveryExpiredBot(t *testing.T) {
	var mu sync.Mutex
	var attempts []int
	const size = int64(4) << 30
	file := prepare(t, 4, size, func(_ context.Context, bot int, req *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
		if req.Limit != maxBlockSize || req.Offset != size-maxBlockSize {
			return nil, fmt.Errorf("wrong seek offset/limit: %d/%d", req.Offset, req.Limit)
		}
		mu.Lock()
		attempts = append(attempts, bot)
		mu.Unlock()
		if req.Location.(*tg.InputDocumentFileLocation).FileReference[1] == 1 {
			return nil, tgerr.New(400, "FILE_REFERENCE_EXPIRED")
		}
		return &tg.UploadFile{Bytes: bytes.Repeat([]byte{77}, req.Limit)}, nil
	})
	reader, err := NewPool(4, 8, time.Second, 3).Open(t.Context(), file, size-2, size-1)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(data, []byte{77, 77}) {
		t.Fatalf("%x: %v", data, err)
	}
	if len(attempts) != 5 {
		t.Fatal(attempts)
	}
	for i, bot := range attempts {
		if bot != (file.first+i)%4 {
			t.Fatal(attempts)
		}
	}
}

func TestRetryOnTimeoutAndShortBlock(t *testing.T) {
	var calls atomic.Int32
	file := prepare(t, 3, 4<<20, func(ctx context.Context, _ int, req *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
		switch calls.Add(1) {
		case 1:
			<-ctx.Done()
			return nil, ctx.Err()
		case 2:
			return &tg.UploadFile{}, nil
		default:
			return &tg.UploadFile{Bytes: []byte("ok")}, nil
		}
	})
	r, err := NewPool(1, 1, 25*time.Millisecond, 2).Open(t.Context(), file, 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if string(b) != "ok" || err != nil || calls.Load() != 3 {
		t.Fatalf("%q %v", b, err)
	}
}

func TestSharedBudgetAndDisconnect(t *testing.T) {
	started := make(chan struct{}, 32)
	file := prepare(t, 4, 32<<20, func(ctx context.Context, _ int, _ *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	pool := NewPool(4, 8, time.Minute, 3)
	var readers []io.ReadCloser
	for range 3 {
		r, err := pool.Open(t.Context(), file, 0, file.Info.FileSize-1)
		if err != nil {
			t.Fatal(err)
		}
		readers = append(readers, r)
	}
	for range 4 {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("RPC pool did not fill")
		}
	}
	if len(pool.rpcs) != 4 || len(pool.buffers) > 8 {
		t.Fatal("global budget exceeded")
	}
	var wg sync.WaitGroup
	for _, r := range readers {
		wg.Add(1)
		go func() { defer wg.Done(); r.Close() }()
	}
	wg.Wait()
	if len(pool.rpcs) != 0 || len(pool.buffers) != 0 {
		t.Fatal("disconnect leaked permits")
	}
}

func TestFirstByteDoesNotWaitForSlowHelper(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	slowStarted := make(chan struct{})
	slow := NewSource(nil, func(ctx context.Context) (*types.File, error) {
		close(slowStarted)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	fast := NewSource(fakeRPC(func(context.Context, *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
		return &tg.UploadFile{Bytes: []byte{'x'}}, nil
	}).get, func(context.Context) (*types.File, error) { return testMeta(0, 1, 4<<20), nil })
	file, err := Resolve(ctx, []*Source{slow, fast}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	<-slowStarted
	reader, err := NewPool(4, 8, time.Second, 3).Open(ctx, file, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if string(data) != "x" || err != nil {
		t.Fatalf("%q %v", data, err)
	}
	cancel()
	<-slow.ready
}
