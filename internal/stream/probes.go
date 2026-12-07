package stream

import (
	"context"
	"sync"

	"EverythingSuckz/fsb/internal/types"
	"github.com/gotd/td/tg"
)

// Players often reopen the first block after inspecting the index at EOF.
// Keep one head and one tail for the entire process. Entries contain only
// immutable document bytes. Each GET still resolves its own bot references.
type probeKey struct {
	id, size, offset int64
	dc               int
}

type probeBlock struct {
	key  probeKey
	data []byte
}

type probeCache struct {
	mu    sync.Mutex
	edges [2]probeBlock
}

func probeIndex(f *types.File, offset int64) int {
	doc, ok := f.Location.(*tg.InputDocumentFileLocation)
	if !ok || doc.ThumbSize != "" || f.ID == 0 || f.FileSize < 4*maxBlockSize {
		return -1
	}
	switch offset {
	case 0:
		return 0
	case (f.FileSize - 1) / maxBlockSize * maxBlockSize:
		return 1
	default:
		return -1
	}
}

func (c *probeCache) get(i int, key probeKey) []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.edges[i].key == key {
		return c.edges[i].data
	}
	return nil
}

func (c *probeCache) put(i int, key probeKey, data []byte) {
	if int64(len(data)) != min(int64(maxBlockSize), key.size-key.offset) {
		return
	}
	if cap(data) > maxBlockSize {
		// A decoder may return a slice backed by a larger transport buffer.
		owned := make([]byte, len(data))
		copy(owned, data)
		data = owned
	}
	c.mu.Lock()
	c.edges[i] = probeBlock{key: key, data: data}
	c.mu.Unlock()
}

// Prime uses the main bot's own forwarded message while the admin opens the
// link. This speculative read never queues for resources or delays the reply.
func (p *Pool) Prime(ctx context.Context, f *types.File, get getFileFunc) {
	if probeIndex(f, 0) < 0 || len(p.buffers) > 0 || !p.priming.CompareAndSwap(false, true) {
		return
	}
	key := probeKey{f.ID, f.FileSize, 0, f.DCID}
	if p.probes.get(0, key) != nil || !tryAcquire(p.buffers) {
		p.priming.Store(false)
		return
	}
	if !tryAcquire(p.rpcs) {
		<-p.buffers
		p.priming.Store(false)
		return
	}
	go func() {
		defer func() {
			<-p.buffers
			p.priming.Store(false)
			<-p.rpcs
		}()
		ctx, cancel := context.WithTimeout(ctx, p.timeout)
		defer cancel()
		r, err := get(ctx, f.DCID, &tg.UploadGetFileRequest{Location: f.Location, Limit: maxBlockSize})
		if file, ok := r.(*tg.UploadFile); err == nil && ok {
			p.probes.put(0, key, file.Bytes)
		}
	}()
}

func tryAcquire(sem chan struct{}) bool {
	select {
	case sem <- struct{}{}:
		return true
	default:
		return false
	}
}
