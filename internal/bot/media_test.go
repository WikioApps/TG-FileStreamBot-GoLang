package bot

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type testMediaConn struct {
	closed bool
	calls  int
}

func (c *testMediaConn) Invoke(_ context.Context, _ bin.Encoder, out bin.Decoder) error {
	c.calls++
	out.(*tg.UploadFileBox).File = &tg.UploadFile{Bytes: []byte{1}}
	return nil
}
func (c *testMediaConn) Close() error { c.closed = true; return nil }

func TestForeignDCConnectionReuse(t *testing.T) {
	route := newMediaConnection()
	var opened []*testMediaConn
	open := func(_ context.Context, dc int, max int64) (telegram.CloseInvoker, error) {
		if max != 1 {
			t.Fatalf("DC %d requested %d connections", dc, max)
		}
		if len(opened) > 0 && !opened[len(opened)-1].closed {
			t.Fatal("previous media connection is still open")
		}
		c := new(testMediaConn)
		opened = append(opened, c)
		return c, nil
	}
	for _, dc := range []int{2, 2, 4, 4} {
		if _, err := route.get(t.Context(), dc, &tg.UploadGetFileRequest{}, open); err != nil {
			t.Fatal(err)
		}
	}
	if len(opened) != 2 || opened[0].calls != 2 || opened[1].calls != 2 {
		t.Fatal("media connection was not reused")
	}
}

func TestMediaEndpointFallback(t *testing.T) {
	for _, tc := range []struct {
		name           string
		opts           []tg.DCOption
		failure        error
		media, regular int
	}{
		{"advertised", []tg.DCOption{{ID: 4, MediaOnly: true}}, nil, 1, 0},
		{"unreachable", []tg.DCOption{{ID: 4, MediaOnly: true}}, context.DeadlineExceeded, 1, 1},
		{"other DC", []tg.DCOption{{ID: 2, MediaOnly: true}}, nil, 0, 1},
		{"CDN", []tg.DCOption{{ID: 4, MediaOnly: true, CDN: true}}, nil, 0, 1},
		{"flood wait", []tg.DCOption{{ID: 4, MediaOnly: true}}, tgerr.New(420, "FLOOD_WAIT_10"), 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var media, regular int
			preferred := func(ctx context.Context, dc int, max int64) (telegram.CloseInvoker, error) {
				media++
				if _, ok := ctx.Deadline(); !ok || dc != 4 || max != 1 {
					t.Error("unbounded or incorrect media connection")
				}
				if tc.failure != nil {
					return nil, tc.failure
				}
				return new(testMediaConn), nil
			}
			fallback := func(context.Context, int, int64) (telegram.CloseInvoker, error) {
				regular++
				return new(testMediaConn), nil
			}
			_, err := openMediaDC(t.Context(), 4, 1, tc.opts, preferred, fallback)
			if media != tc.media || regular != tc.regular || (err != nil) != (tc.name == "flood wait") {
				t.Fatalf("media=%d regular=%d: %v", media, regular, err)
			}
		})
	}
}

func TestWarmMediaDoesNotBlockCancelledSeek(t *testing.T) {
	route := newMediaConnection()
	entered, finish := make(chan struct{}), make(chan struct{})
	var opened atomic.Int32
	open := func(context.Context, int, int64) (telegram.CloseInvoker, error) {
		opened.Add(1)
		close(entered)
		<-finish
		return new(testMediaConn), nil
	}
	route.warm(t.Context(), 2, time.Second, open)
	<-entered
	route.warm(t.Context(), 2, time.Second, open)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := route.get(ctx, 2, &tg.UploadGetFileRequest{}, open); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting seek: %v", err)
	}
	close(finish)
	if _, err := route.get(t.Context(), 2, &tg.UploadGetFileRequest{}, open); err != nil || opened.Load() != 1 {
		t.Fatalf("warmed connection opened %d times: %v", opened.Load(), err)
	}
}
