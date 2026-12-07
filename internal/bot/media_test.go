package bot

import (
	"context"
	"testing"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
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
	var route mediaConnection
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
