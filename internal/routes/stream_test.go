package routes

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/stream"
	"EverythingSuckz/fsb/internal/types"
	"EverythingSuckz/fsb/internal/utils"
	"github.com/celestix/gotgproto/sessionMaker"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"go.uber.org/zap"
)

const fixtureBlock = 1 << 20

// Exercise gotd's real TL response codec with a distinct expiring reference per bot.
type mediaRPC struct {
	id      int
	size    int64
	calls   atomic.Int64
	lookups atomic.Int32
}

func (b *mediaRPC) file(context.Context) (*types.File, error) {
	generation := b.lookups.Add(1)
	return &types.File{ID: 42, FileName: "sample.mp4", FileSize: b.size, MimeType: "application/octet-stream",
		Location: &tg.InputDocumentFileLocation{ID: 42, AccessHash: int64(b.id), FileReference: []byte{byte(b.id), byte(generation)}}}, nil
}

func (b *mediaRPC) Invoke(_ context.Context, input bin.Encoder, output bin.Decoder) error {
	req := input.(*tg.UploadGetFileRequest)
	loc := req.Location.(*tg.InputDocumentFileLocation)
	if loc.AccessHash != int64(b.id) || len(loc.FileReference) != 2 || loc.FileReference[0] != byte(b.id) {
		return fmt.Errorf("bot %d received another bot's reference", b.id)
	}
	b.calls.Add(1)
	if req.Offset >= b.size/2 && loc.FileReference[1] == 1 {
		return tgerr.New(400, "FILE_REFERENCE_EXPIRED")
	}
	if req.Limit != fixtureBlock || req.Offset%fixtureBlock != 0 {
		return fmt.Errorf("unaligned upload.getFile: %d/%d", req.Offset, req.Limit)
	}
	count := min(int64(req.Limit), b.size-req.Offset)
	marker := byte((req.Offset / fixtureBlock) % 251)
	reply := tg.UploadFile{Type: &tg.StorageFileMp4{}, Bytes: bytes.Repeat([]byte{marker}, int(count))}
	var wire bin.Buffer
	if err := reply.Encode(&wire); err != nil {
		return err
	}
	return output.Decode(&wire)
}

func testServer(t testing.TB, size int64) (string, []*mediaRPC) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	previous := config.ValueOf.HashLength
	config.ValueOf.HashLength = 6
	t.Cleanup(func() { config.ValueOf.HashLength = previous })
	bots := make([]*mediaRPC, 4)
	for i := range bots {
		bots[i] = &mediaRPC{id: i + 1, size: size}
	}
	pool := stream.NewPool(4, 8, 5*time.Second, 3)
	resolve := func(ctx context.Context, _ int) (*stream.File, error) {
		sources := make([]*stream.Source, 0, len(bots))
		for _, bot := range bots {
			api := tg.NewClient(bot)
			sources = append(sources, stream.NewSource(func(ctx context.Context, _ int, r *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
				return api.UploadGetFile(ctx, r)
			}, bot.file))
		}
		return stream.Resolve(ctx, sources, time.Second)
	}
	r := gin.New()
	h := streamHandler(pool, 8, zap.NewNop(), resolve)
	r.GET("/stream/:messageID", h)
	r.HEAD("/stream/:messageID", h)
	r.OPTIONS("/stream/:messageID", h)
	server := httptest.NewServer(r)
	t.Cleanup(server.Close)
	hash := utils.GetShortHash(utils.FileHash(&types.File{ID: 42, FileName: "sample.mp4", FileSize: size, MimeType: "application/octet-stream"}))
	return server.URL + "/stream/51?hash=" + hash, bots
}

func TestPlayerRequests(t *testing.T) {
	const size = int64(4) << 30
	url, bots := testServer(t, size)
	res, err := http.Head(url)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || res.ContentLength != size || res.Header.Get("Accept-Ranges") != "bytes" || res.Header.Get("Content-Type") != "video/mp4" {
		t.Fatalf("HEAD %d %v", res.StatusCode, res.Header)
	}
	for _, b := range bots {
		if b.calls.Load() != 0 {
			t.Fatal("HEAD downloaded media")
		}
	}
	for _, tt := range []struct {
		header       string
		status       int
		body         int
		contentRange string
	}{
		{"bytes=-7", 206, 7, fmt.Sprintf("bytes %d-%d/%d", size-7, size-1, size)},
		{"bytes=2147483647-2147483649", 206, 3, fmt.Sprintf("bytes 2147483647-2147483649/%d", size)},
		{"bytes=4294967293-", 206, 3, fmt.Sprintf("bytes %d-%d/%d", size-3, size-1, size)},
		{"bytes=not-a-range", 416, 0, fmt.Sprintf("bytes */%d", size)},
		{"bytes=4294967296-", 416, 0, fmt.Sprintf("bytes */%d", size)},
	} {
		req, _ := http.NewRequest(http.MethodGet, url+"&d=true", nil)
		req.Header.Set("Range", tt.header)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != tt.status || res.Header.Get("Content-Range") != tt.contentRange {
			t.Fatalf("%s: %d %v, %v", tt.header, res.StatusCode, res.Header, err)
		}
		if tt.status == 206 && (len(body) != tt.body || res.ContentLength != int64(tt.body) || res.Header.Get("Content-Disposition") != "attachment; filename=sample.mp4") {
			t.Fatalf("%s: %x, %v", tt.header, body, res.Header)
		}
	}
}

func TestWebPlayerPreflightAndCachedRangeAuthorization(t *testing.T) {
	url, bots := testServer(t, 4*fixtureBlock)
	req, _ := http.NewRequest(http.MethodOptions, url, nil)
	req.Header.Set("Origin", "https://web.stremio.com")
	req.Header.Set("Access-Control-Request-Headers", "Range")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 204 || res.Header.Get("Access-Control-Allow-Origin") != "*" || res.Header.Get("Access-Control-Allow-Headers") != "Range" {
		t.Fatalf("preflight %d %v", res.StatusCode, res.Header)
	}
	for _, b := range bots {
		if b.lookups.Load() != 0 {
			t.Fatal("preflight contacted Telegram")
		}
	}
	for _, tc := range []struct {
		link   string
		status int
	}{{url, 206}, {url + "invalid", 400}, {url, 206}} {
		req, _ = http.NewRequest(http.MethodGet, tc.link, nil)
		req.Header.Set("Range", "bytes=0-1")
		res, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != tc.status || tc.status == 206 && !bytes.Equal(body, []byte{0, 0}) {
			t.Fatalf("cached probe: %d %q %v", res.StatusCode, body, err)
		}
	}
	var calls int64
	for _, b := range bots {
		calls += b.calls.Load()
	}
	if calls != 1 {
		t.Fatalf("repeated probe made %d media RPCs", calls)
	}
}

func TestDeplexoStream4GiB(t *testing.T) {
	if os.Getenv("FSB_TEST_4G") != "1" {
		t.Skip("enable FSB_TEST_4G for the container memory check")
	}
	const size = int64(4) << 30
	dir := t.TempDir()
	for i := range 4 {
		conn := sessionMaker.SqlSession(sqlite.Open(filepath.Join(dir, fmt.Sprintf("bot-%d.session", i))))
		peer, _, err := sessionMaker.NewSessionStorage(t.Context(), conn, false)
		if err != nil {
			t.Fatal(err)
		}
		db, err := peer.SqlSession.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
	}
	utils.InitLogger(false)
	url, bots := testServer(t, size)
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.ContentLength != size {
		t.Fatalf("GET: %s %v", res.Status, res.Header)
	}
	var offset int64
	buf := make([]byte, 64<<10)
	for offset < size {
		n, err := io.ReadFull(res.Body, buf)
		if err != nil {
			t.Fatalf("download at %d: %v", offset, err)
		}
		marker := byte((offset / fixtureBlock) % 251)
		if bytes.Count(buf[:n], []byte{marker}) != n {
			t.Fatalf("incorrect content at %d", offset)
		}
		offset += int64(n)
	}
	if n, err := res.Body.Read(buf); n != 0 || err != io.EOF {
		t.Fatalf("trailing data: %d %v", n, err)
	}
	for _, bot := range bots {
		if bot.lookups.Load() < 2 || bot.calls.Load() == 0 {
			t.Fatalf("missing use/renewal for bot %d", bot.id)
		}
	}
	t.Log("Verified", strconv.FormatInt(offset, 10), "ordered HTTP bytes with four bot accounts and midstream reference renewal")
}

func BenchmarkMediaHTTP(b *testing.B) {
	const size = int64(32) << 20
	for _, tc := range []struct {
		name   string
		ranges []string
		length int64
	}{
		{"PlayerProbes", []string{"bytes=0-1", "bytes=-65536", "bytes=0-65535"}, 2 + 2*65536},
		{"SequentialDDL", []string{""}, size},
	} {
		b.Run(tc.name, func(b *testing.B) {
			url, bots := testServer(b, size)
			b.SetBytes(tc.length)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				var total int64
				for _, value := range tc.ranges {
					req, err := http.NewRequestWithContext(b.Context(), http.MethodGet, url+"&d=true", nil)
					if err != nil {
						b.Fatal(err)
					}
					if value != "" {
						req.Header.Set("Range", value)
					}
					res, err := http.DefaultClient.Do(req)
					if err != nil {
						b.Fatal(err)
					}
					n, err := io.Copy(io.Discard, res.Body)
					res.Body.Close()
					if err != nil {
						b.Fatal(err)
					}
					total += n
				}
				if total != tc.length {
					b.Fatalf("received %d bytes, want %d", total, tc.length)
				}
			}
			b.StopTimer()
			var calls int64
			for _, bot := range bots {
				calls += bot.calls.Load()
			}
			b.ReportMetric(float64(calls)/float64(b.N), "mediaRPC/op")
		})
	}
}
