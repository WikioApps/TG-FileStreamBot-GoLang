package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/stream"
	"go.uber.org/zap"
)

func TestHealthDuringTelegramStartup(t *testing.T) {
	ready, media := make(chan struct{}), make(chan struct{})
	r := getRouter(zap.NewNop(), stream.NewPool(4, 8, time.Second, 3), new(bot.Workers), ready, media)
	check := func(path string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != want {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
	check("/healthz", 200)
	check("/readyz", 503)
	check("/stream/1", 503)
	close(media)
	check("/stream/1", 400)
	check("/readyz", 503)
	close(ready)
	check("/readyz", 200)
	check("/", 200)
}
