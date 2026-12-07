package bot

import (
	"context"
	"time"

	"github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/contrib/middleware/ratelimit"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"golang.org/x/time/rate"
)

func helperMiddleware() []telegram.Middleware {
	control := telegram.MiddlewareFunc(func(next tg.Invoker) telegram.InvokeFunc {
		limited := ratelimit.New(rate.Every(100*time.Millisecond), 5).Handle(next)
		wait := floodwait.NewSimpleWaiter().WithMaxRetries(10).Handle(limited)
		return func(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
			if _, downloading := in.(*tg.UploadGetFileRequest); downloading {
				// The block pool limits this RPC and StreamClient observes its flood waits.
				return next.Invoke(ctx, in, out)
			}
			return wait(ctx, in, out)
		}
	})
	return []telegram.Middleware{control}
}
