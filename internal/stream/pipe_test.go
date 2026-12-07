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

func TestPrimingCachesOnlyCompleteMatchingBytes(t *testing.T) {
	const size = 4 * maxBlockSize
	pool := NewPool(1, 2, time.Second, 1)
	var reads atomic.Int32
	file := prepare(t, 1, size, func(_ context.Context, _ int, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
		reads.Add(1)
		return &tg.UploadFile{Bytes: bytes.Repeat([]byte{'t'}, r.Limit)}, nil
	})
	// Simulate the main bot receiving the forwarded file before any HTTP GET.
	prime := func(data []byte) {
		t.Helper()
		pool.Prime(t.Context(), file.Info, func(_ context.Context, _ int, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
			if r.Location != file.Info.Location || r.Offset != 0 || r.Limit != maxBlockSize {
				t.Errorf("unexpected prime %d/%d", r.Offset, r.Limit)
			}
			return &tg.UploadFile{Bytes: data}, nil
		})
		// A one-RPC pool gives the permit back when the background read ends.
		pool.rpcs <- struct{}{}
		<-pool.rpcs
	}
	key := probeKey{file.Info.ID, size, 0, file.Info.DCID}
	prime([]byte{1})
	if pool.probes.get(0, key) != nil {
		t.Fatal("cached a partial block")
	}
	prime(bytes.Repeat([]byte{'h'}, maxBlockSize))
	for _, check := range []struct {
		offset int64
		want   string
		reads  int32
	}{
		{0, "hh", 0}, {511, "hh", 0}, {size - 2, "tt", 1}, {size - 7, "tt", 1}, {maxBlockSize, "tt", 2},
	} {
		var out bytes.Buffer
		if err := pool.WriteRange(t.Context(), &out, file, check.offset, check.offset+1); err != nil || out.String() != check.want || reads.Load() != check.reads {
			t.Fatalf("offset %d: %q, %v, %d reads", check.offset, out.String(), err, reads.Load())
		}
	}
	// A different immutable Telegram document of identical length must miss.
	file.Info.ID++
	file.Info.Location.(*tg.InputDocumentFileLocation).ID++
	var out bytes.Buffer
	if err := pool.WriteRange(t.Context(), &out, file, 0, 1); err != nil || out.String() != "tt" || reads.Load() != 3 {
		t.Fatalf("different document got %q, %v; %d reads", out.String(), err, reads.Load())
	}
}

func TestPausedBotsRotateOrWait(t *testing.T) {
	for _, allPaused := range []bool{false, true} {
		var until time.Time
		var calls atomic.Int32
		file := prepare(t, 2, 4*maxBlockSize, func(_ context.Context, bot int, _ *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
			if calls.Add(1) == 1 {
				until = time.Now().Add(35 * time.Millisecond)
			}
			if (bot == 0 || allPaused) && time.Now().Before(until) {
				return nil, &types.DownloadPause{Until: until}
			}
			return &tg.UploadFile{Bytes: []byte{'x'}}, nil
		})
		file.first = 0
		p := NewPool(1, 1, time.Second, 0)
		var out bytes.Buffer
		if err := p.WriteRange(t.Context(), &out, file, 0, 0); err != nil || out.String() != "x" {
			t.Fatalf("all paused %t: %v, %q", allPaused, err, out.String())
		}
		if !allPaused && calls.Load() != 2 {
			t.Errorf("expected immediate failover, got %d calls", calls.Load())
		}
		if allPaused && time.Now().Before(until) {
			t.Error("did not observe Telegram's wait")
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write([]byte) (int, error) { return 0, nil }

func TestDirectWriterFailureReleasesWindow(t *testing.T) {
	f := prepare(t, 4, 12*maxBlockSize, func(_ context.Context, _ int, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
		return &tg.UploadFile{Bytes: make([]byte, r.Limit)}, nil
	})
	p := NewPool(4, 8, time.Second, 1)
	if err := p.WriteRange(t.Context(), shortWriter{}, f, 0, f.Info.FileSize-1); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write: %v", err)
	}
	if len(p.buffers) != 0 || len(p.rpcs) != 0 {
		t.Fatal("writer failure leaked a permit")
	}
}

func TestPausedFirstResponderYieldsToPendingHelper(t *testing.T) {
	paused := make(chan struct{})
	var once sync.Once
	until := time.Now().Add(time.Hour)
	first := NewSource(fakeRPC(func(context.Context, *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
		once.Do(func() { close(paused) })
		return nil, &types.DownloadPause{Until: until}
	}).get, func(context.Context) (*types.File, error) { return testMeta(0, 1, 4*maxBlockSize), nil })
	helper := NewSource(fakeRPC(func(context.Context, *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
		return &tg.UploadFile{Bytes: []byte{'y'}}, nil
	}).get, func(ctx context.Context) (*types.File, error) {
		select {
		case <-paused:
			return testMeta(1, 1, 4*maxBlockSize), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	file, err := Resolve(t.Context(), []*Source{first, helper}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := NewPool(1, 1, time.Second, 0).WriteRange(t.Context(), &out, file, 0, 0); err != nil || out.String() != "y" {
		t.Fatalf("pending helper: %q, %v", out.String(), err)
	}
}
