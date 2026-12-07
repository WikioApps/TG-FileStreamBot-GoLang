package stream

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"EverythingSuckz/fsb/internal/types"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type getFileFunc func(context.Context, int, *tg.UploadGetFileRequest) (tg.UploadFileClass, error)

// Each Source belongs to one bot on one HTTP request.
type Source struct {
	getFile getFileFunc
	refresh func(context.Context) (*types.File, error)
	ready   chan struct{}
	initErr error

	mu   sync.Mutex
	file *types.File
}

func NewSource(getFile getFileFunc, refresh func(context.Context) (*types.File, error)) *Source {
	return &Source{getFile: getFile, refresh: refresh, ready: make(chan struct{})}
}

type File struct {
	Info    *types.File
	sources []*Source
	first   int

	lookupMu sync.Mutex
	pending  int
	changed  chan struct{}
}

// A paused bot may resolve first. Wake every affected block when another
// bot joins instead of sleeping through a healthy helper's arrival.
func (f *File) lookupFinished() {
	f.lookupMu.Lock()
	defer f.lookupMu.Unlock()
	close(f.changed)
	f.pending--
	if f.pending == 0 {
		f.changed = nil
	} else {
		f.changed = make(chan struct{})
	}
}

func (f *File) nextLookup() <-chan struct{} {
	f.lookupMu.Lock()
	defer f.lookupMu.Unlock()
	return f.changed
}

// Start every bot's metadata RPC in parallel. Playback can start with the first
// successful bot. Other bots join the rotation as their own references arrive.
func Resolve(ctx context.Context, sources []*Source, timeout time.Duration) (*File, error) {
	type lookup struct {
		i    int
		file *types.File
	}
	resolved := &File{sources: sources, pending: len(sources), changed: make(chan struct{})}
	done := make(chan lookup, len(sources))
	for i, source := range sources {
		go func() {
			rpcCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			file, err := source.refresh(rpcCtx)
			if err == nil && (file == nil || file.Location == nil) {
				err = errors.New("missing file location")
			}
			source.file, source.initErr = file, err
			close(source.ready)
			resolved.lookupFinished()
			if err != nil {
				file = nil
			}
			done <- lookup{i, file}
		}()
	}
	for range sources {
		select {
		case r := <-done:
			if r.file != nil {
				resolved.Info, resolved.first = r.file, r.i
				return resolved, nil
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return nil, errors.New("no bot could read this file from the log channel")
}

func (s *Source) available() bool {
	select {
	case <-s.ready:
		return s.initErr == nil
	default:
		return false
	}
}

func (s *Source) awaitReady(ctx context.Context, grace time.Duration) {
	select {
	case <-s.ready:
		return
	default:
	}
	select {
	case <-s.ready:
	case <-ctx.Done():
	case <-time.After(grace):
	}
}

func (s *Source) current(ctx context.Context) (*types.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.file == nil {
		file, err := s.refresh(ctx)
		if err != nil {
			return nil, err
		}
		if file == nil || file.Location == nil {
			return nil, errors.New("missing refreshed file location")
		}
		s.file = file
	}
	return s.file, nil
}

func (s *Source) fetch(ctx context.Context, id, size, offset, limit int64) ([]byte, error) {
	file, err := s.current(ctx)
	if err != nil {
		return nil, err
	}
	if file.ID != id || file.FileSize != size {
		return nil, errors.New("media changed during download")
	}
	response, err := s.getFile(ctx, file.DCID, &tg.UploadGetFileRequest{
		Location: file.Location, Offset: offset, Limit: int(limit),
	})
	if err != nil {
		if expired(err) {
			s.mu.Lock()
			// An older RPC can fail after another block refreshed this bot.
			if s.file == file {
				s.file = nil
			}
			s.mu.Unlock()
		}
		return nil, err
	}
	result, ok := response.(*tg.UploadFile)
	if !ok {
		return nil, fmt.Errorf("unexpected upload.getFile response %T", response)
	}
	return result.Bytes, nil
}

func expired(err error) bool {
	return tgerr.Is(err, "FILE_REFERENCE_EXPIRED", "FILE_REFERENCE_INVALID", "FILEREF_UPGRADE_NEEDED")
}
