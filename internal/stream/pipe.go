package stream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"EverythingSuckz/fsb/internal/types"
)

const maxBlockSize = 1 << 20

func blockSize(fileSize int64) int64 {
	switch {
	case fileSize >= 4<<20:
		return maxBlockSize
	case fileSize >= 512<<10:
		return 256 << 10
	default:
		return 64 << 10
	}
}

// Pool shares both limits across requests, including overlapping HTTP ranges.
type Pool struct {
	rpcs    chan struct{}
	buffers chan struct{}
	timeout time.Duration
	retries int
	probes  probeCache
	priming atomic.Bool
}

func NewPool(concurrency, window int, timeout time.Duration, retries int) *Pool {
	return &Pool{
		rpcs: make(chan struct{}, concurrency), buffers: make(chan struct{}, window),
		timeout: timeout, retries: retries,
	}
}

type block struct {
	data []byte
	err  error
}

func (p *Pool) download(ctx context.Context, file *File, first int, offset, limit, left, right int64) block {
	index := probeIndex(file.Info, offset)
	key := probeKey{file.Info.ID, file.Info.FileSize, offset, file.Info.DCID}
	if index >= 0 {
		if data := p.probes.get(index, key); data != nil {
			return block{data: data[left:right]}
		}
	}
	var lastErr error
	// A complete cycle can renew each bot once without consuming its retry.
	renewals := len(file.sources)
	waitBudget := p.timeout
	for failures := 0; failures <= p.retries; {
		changed := file.nextLookup()
		var earliest time.Time
		madeAttempt := false
		for n := range file.sources {
			if err := ctx.Err(); err != nil {
				return block{err: err}
			}
			source := file.sources[(first+n)%len(file.sources)]
			if !source.available() {
				continue
			}
			rpcCtx, cancel := context.WithTimeout(ctx, p.timeout)
			data, err := source.fetch(rpcCtx, file.Info.ID, file.Info.FileSize, offset, limit)
			cancel()
			if err == nil {
				if int64(len(data)) >= right && int64(len(data)) <= limit {
					if index >= 0 {
						p.probes.put(index, key, data)
					}
					return block{data: data[left:right]}
				}
				err = io.ErrUnexpectedEOF
			}
			lastErr = err
			var pause *types.DownloadPause
			if errors.As(err, &pause) {
				if earliest.IsZero() || pause.Until.Before(earliest) {
					earliest = pause.Until
				}
				continue
			}
			madeAttempt = true
			if expired(err) && renewals > 0 {
				renewals--
			} else {
				failures++
				if failures > p.retries {
					break
				}
			}
		}
		if madeAttempt {
			// A failed first responder might still be the only ready source.
			if failures > 0 && failures <= p.retries && changed != nil {
				select {
				case <-changed:
				case <-ctx.Done():
					return block{err: ctx.Err()}
				case <-time.After(min(75*time.Millisecond, p.timeout/4)):
				}
			}
			continue
		}
		if earliest.IsZero() {
			return block{err: errors.New("no available Telegram source")}
		}
		// Every ready bot is paused. Short Telegram waits are recoverable.
		delay := max(time.Millisecond, time.Until(earliest))
		if waitBudget <= 0 || (delay > waitBudget && changed == nil) {
			break
		}
		began := time.Now()
		select {
		case <-ctx.Done():
			return block{err: ctx.Err()}
		case <-changed:
		case <-time.After(min(delay, waitBudget)):
		}
		waitBudget -= time.Since(began)
	}
	return block{err: fmt.Errorf("download at offset %d: %w", offset, lastErr)}
}

type reader struct {
	*io.PipeReader
	cancel context.CancelFunc
	done   chan struct{}
}

func (r *reader) Close() error {
	r.cancel()
	err := r.PipeReader.Close()
	<-r.done
	return err
}

func acquire(ctx context.Context, sem chan struct{}) bool {
	if ctx.Err() != nil {
		return false
	}
	select {
	case sem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (p *Pool) start(ctx context.Context, file *File, start, end int64) (<-chan chan block, error) {
	if len(file.sources) == 0 || start < 0 || end < start || end >= file.Info.FileSize {
		return nil, fmt.Errorf("invalid stream range or missing sources")
	}
	ordered := make(chan chan block, cap(p.buffers))
	go p.schedule(ctx, file, blockSize(file.Info.FileSize), start, end, ordered)
	return ordered, nil
}

// writeBlocks holds each buffer permit through the final socket write. After
// an error, cancel and drain all published slots to return their permits.
func (p *Pool) writeBlocks(ctx context.Context, cancel context.CancelFunc, w io.Writer, ordered <-chan chan block) error {
	var err error
	for slot := range ordered {
		result := <-slot
		if err == nil {
			err = result.err
			if err == nil {
				var n int
				n, err = w.Write(result.data)
				if err == nil && n != len(result.data) {
					err = io.ErrShortWrite
				}
			}
			if err != nil {
				cancel()
			}
		}
		<-p.buffers
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}

// WriteRange delivers whole ordered blocks directly to the HTTP writer.
func (p *Pool) WriteRange(ctx context.Context, w io.Writer, file *File, start, end int64) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ordered, err := p.start(ctx, file, start, end)
	if err != nil {
		return err
	}
	return p.writeBlocks(ctx, cancel, w, ordered)
}

func (p *Pool) Open(ctx context.Context, file *File, start, end int64) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	ordered, err := p.start(ctx, file, start, end)
	if err != nil {
		cancel()
		return nil, err
	}
	pr, pw := io.Pipe()
	r := &reader{pr, cancel, make(chan struct{})}
	go func() {
		defer close(r.done)
		defer cancel()
		pw.CloseWithError(p.writeBlocks(ctx, cancel, pw, ordered))
	}()
	return r, nil
}

func (p *Pool) schedule(ctx context.Context, file *File, limit, start, end int64, ordered chan<- chan block) {
	defer close(ordered)
	aligned := start - start%limit
	lastBlock := (end - aligned) / limit
	for n := int64(0); n <= lastBlock; n++ {
		if !acquire(ctx, p.buffers) {
			return
		}
		if !acquire(ctx, p.rpcs) {
			<-p.buffers
			return
		}
		offset := aligned + n*limit
		left := max(int64(0), start-offset)
		right := min(limit, end-offset+1)
		first := (file.first + int(n%int64(len(file.sources)))) % len(file.sources)
		slot := make(chan block, 1)
		// Each published slot owns a buffer permit, so it always fits in ordered.
		ordered <- slot
		go func() {
			// Only the first wave can queue every RPC on the one bot whose
			// metadata arrived first. Give each preferred helper a brief head
			// start while block zero is already in flight.
			if n > 0 && n < int64(len(file.sources)) && cap(p.rpcs) > 1 {
				file.sources[first].awaitReady(ctx, min(75*time.Millisecond, p.timeout/4))
			}
			result := p.download(ctx, file, first, offset, limit, left, right)
			<-p.rpcs
			slot <- result
		}()
	}
}
