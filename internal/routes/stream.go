package routes

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/stream"
	"EverythingSuckz/fsb/internal/types"
	"EverythingSuckz/fsb/internal/utils"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

func Load(log *zap.Logger, r *gin.Engine, pool *stream.Pool) {
	c := config.ValueOf
	timeout := time.Duration(c.StreamTimeoutSec) * time.Second
	log = log.Named("Stream")
	handler := streamHandler(pool, c.StreamBufferCount, log, func(ctx context.Context, id int) (*stream.File, error) {
		return streamSources(ctx, bot.GetAllClients(), id, timeout, log)
	})
	r.GET("/stream/:messageID", handler)
	r.HEAD("/stream/:messageID", handler)
	r.OPTIONS("/stream/:messageID", handler)
}

func streamSources(ctx context.Context, clients []*bot.StreamClient, id int, timeout time.Duration, log *zap.Logger) (*stream.File, error) {
	sources := make([]*stream.Source, len(clients))
	for i, client := range clients {
		sources[i] = stream.NewSource(client.GetFile, func(ctx context.Context) (*types.File, error) {
			file, err := utils.FileFromMessage(ctx, client.Client, id)
			if err != nil && ctx.Err() == nil {
				log.Warn("Bot could not read the log message", zap.Int64("botID", client.Self.ID), zap.Error(err))
			}
			return file, err
		})
	}
	return stream.Resolve(ctx, sources, timeout)
}

func streamHandler(pool *stream.Pool, maxRequests int, log *zap.Logger, resolve func(context.Context, int) (*stream.File, error)) gin.HandlerFunc {
	active := make(chan struct{}, maxRequests)
	return func(c *gin.Context) {
		w, r := c.Writer, c.Request
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Expose-Headers", "Accept-Ranges, Content-Length, Content-Range, Content-Disposition")
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Range")
			w.Header().Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		id, err := strconv.Atoi(c.Param("messageID"))
		if err != nil || id <= 0 || c.Query("hash") == "" {
			http.Error(w, "invalid message ID or missing hash", http.StatusBadRequest)
			return
		}
		select {
		case active <- struct{}{}:
			defer func() { <-active }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "stream server busy", http.StatusServiceUnavailable)
			return
		}
		resolved, err := resolve(ctx, id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		file := resolved.Info
		if !utils.CheckHash(c.Query("hash"), utils.FileHash(file)) {
			http.Error(w, "invalid hash", http.StatusBadRequest)
			return
		}

		w.Header().Set("Accept-Ranges", "bytes")
		start, end := int64(0), file.FileSize-1
		status := http.StatusOK
		if header := r.Header.Get("Range"); header != "" {
			start, end, err = byteRange(header, file.FileSize)
			if err != nil {
				w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", file.FileSize))
				http.Error(w, err.Error(), http.StatusRequestedRangeNotSatisfiable)
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, file.FileSize))
			status = http.StatusPartialContent
		}

		disposition := "inline"
		if c.Query("d") == "true" {
			disposition = "attachment"
		}
		contentType := file.ContentType()
		w.Header().Set("X-Accel-Buffering", "no")
		length := end - start + 1
		w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": file.FileName}))
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		if r.Method == http.MethodHead || length == 0 {
			w.WriteHeader(status)
			return
		}

		w.WriteHeader(status)
		if err := pool.WriteRange(ctx, w, resolved, start, end); err != nil && ctx.Err() == nil && !utils.IsClientDisconnectError(err) {
			log.Error("Incomplete HTTP stream", zap.Int("messageID", id), zap.Error(err))
			if !w.Written() {
				w.Header().Del("Content-Length")
				w.Header().Del("Content-Range")
				w.Header().Del("Content-Disposition")
				w.Header().Del("Content-Type")
				http.Error(w, "Telegram could not deliver the first block", http.StatusBadGateway)
			}
		}
	}
}

// Serve one byte range. For a multipart request, serve its first range as before.
func byteRange(header string, size int64) (int64, int64, error) {
	invalid := errors.New("unsatisfiable byte range")
	value, ok := strings.CutPrefix(header, "bytes=")
	first, _, _ := strings.Cut(value, ",")
	lo, hi, dash := strings.Cut(strings.TrimSpace(first), "-")
	if !ok || !dash || size <= 0 {
		return 0, 0, invalid
	}
	if lo == "" {
		suffix, err := strconv.ParseUint(hi, 10, 63)
		if err != nil || suffix == 0 {
			return 0, 0, invalid
		}
		return size - min(size, int64(suffix)), size - 1, nil
	}
	offset, err := strconv.ParseUint(lo, 10, 63)
	if err != nil || int64(offset) >= size {
		return 0, 0, invalid
	}
	end := size - 1
	if hi != "" {
		limit, err := strconv.ParseUint(hi, 10, 63)
		if err != nil || limit < offset {
			return 0, 0, invalid
		}
		end = min(end, int64(limit))
	}
	return int64(offset), end, nil
}
