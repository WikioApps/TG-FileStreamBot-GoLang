package stream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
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
	var lastErr error
	// Allow one additional reference-renewal turn per bot if they all expire together.
	renewals := len(file.sources)
	skipped := 0
	for attempt, failures := 0, 0; failures <= p.retries; attempt++ {
		if err := ctx.Err(); err != nil {
			return block{err: err}
		}
		source := file.sources[(first+attempt)%len(file.sources)]
		if !source.available() {
			skipped++
			if skipped == len(file.sources) {
				return block{err: errors.New("no available Telegram source")}
			}
			continue
		}
		skipped = 0
		rpcCtx, cancel := context.WithTimeout(ctx, p.timeout)
		data, err := source.fetch(rpcCtx, file.Info.ID, file.Info.FileSize, offset, limit)
		cancel()
		if err == nil {
			if int64(len(data)) >= right && int64(len(data)) <= limit {
				return block{data: data[left:right]}
			}
			err = io.ErrUnexpectedEOF
		}
		lastErr = err
		if expired(err) && renewals > 0 {
			renewals--
		} else {
			failures++
		}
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

func (p *Pool) Open(ctx context.Context, file *File, start, end int64) (io.ReadCloser, error) {
	if len(file.sources) == 0 || start < 0 || end < start || end >= file.Info.FileSize {
		return nil, fmt.Errorf("invalid stream range or missing sources")
	}
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	r := &reader{pr, cancel, make(chan struct{})}
	ordered := make(chan chan block, cap(p.buffers))
	go p.schedule(ctx, file, blockSize(file.Info.FileSize), start, end, ordered)
	go func() {
		defer close(r.done)
		defer cancel()
		var err error
		for slot := range ordered {
			result := <-slot
			if err == nil {
				err = result.err
				if err == nil {
					_, err = pw.Write(result.data)
				}
				if err != nil {
					cancel()
				}
			}
			// The buffer permit covers in-flight, reordered and partially consumed blocks.
			<-p.buffers
		}
		if err == nil {
			err = ctx.Err()
		}
		pw.CloseWithError(err)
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
			result := p.download(ctx, file, first, offset, limit, left, right)
			<-p.rpcs
			slot <- result
		}()
	}
}
