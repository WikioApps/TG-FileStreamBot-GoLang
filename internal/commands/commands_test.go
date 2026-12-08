package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/types"
	"github.com/gotd/td/tg"
	"go.uber.org/zap"
)

type fakeTelegram struct {
	methods                  []string
	last                     page
	pageIDs                  []int
	replyID                  int
	toast                    string
	forwards, reads, primes  int
	editFailure, sendFailure string
	failRead                 bool
	registered               []string
	next                     int
}

func fixture(t *testing.T) (*command, *fakeTelegram) {
	t.Helper()
	prev := *config.ValueOf
	t.Cleanup(func() { *config.ValueOf = prev })
	cfg := config.ValueOf
	cfg.AllowedUsers = []int64{41, 55}
	cfg.LogChannelID = 18
	cfg.HashLength = 6
	cfg.Host = "https://files.example"
	cfg.StreamTimeoutSec = 15
	f := &fakeTelegram{next: 100}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/bot-test/")
		var req struct {
			Chat     int64  `json:"chat_id"`
			ID       int    `json:"message_id"`
			FromChat int64  `json:"from_chat_id"`
			Text     string `json:"text"`
			Rich     page   `json:"rich_message"`
			Reply    struct {
				ID           int  `json:"message_id"`
				AllowMissing bool `json:"allow_sending_without_reply"`
			} `json:"reply_parameters"`
			Commands []struct{ Command string }
			Scope    struct {
				Type string
				Chat int64 `json:"chat_id"`
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		f.methods = append(f.methods, method)
		var result any = true
		switch method {
		case "setMyCommands":
			if req.Scope.Type != "chat" || req.Scope.Chat != 41 && req.Scope.Chat != 55 {
				t.Error("commands escaped admin scope")
			}
			for _, c := range req.Commands {
				f.registered = append(f.registered, c.Command)
			}
		case "sendRichMessage", "editMessageText":
			if (req.Rich.HTML == "") == (req.Rich.Markdown == "") {
				t.Error("expected exactly one rich format")
			}
			if method == "editMessageText" && f.editFailure != "" {
				w.WriteHeader(400)
				json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": 400, "description": f.editFailure})
				f.editFailure = ""
				return
			}
			if method == "sendRichMessage" && f.sendFailure != "" {
				w.WriteHeader(500)
				json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": 500, "description": f.sendFailure})
				f.sendFailure = ""
				return
			}
			id := req.ID
			if method == "sendRichMessage" {
				if req.Reply.ID <= 0 || !req.Reply.AllowMissing {
					t.Error("reply must reference the originating message and allow a deleted parent")
				}
				f.next++
				id = f.next
				f.replyID = req.Reply.ID
			}
			f.last = req.Rich
			f.pageIDs = append(f.pageIDs, id)
			result = messageID{ID: id}
		case "forwardMessage":
			if req.Chat != -1000000000018 || req.FromChat != 41 {
				t.Error("wrong forwarding peer")
			}
			f.forwards++
			result = messageID{ID: 600 + f.forwards}
		case "getMe":
			result = map[string]any{"id": 99, "is_bot": true}
		case "answerCallbackQuery":
			f.toast = req.Text
		case "setChatMenuButton":
		default:
			t.Errorf("unexpected API method %s", method)
		}
		json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
	}))
	t.Cleanup(server.Close)
	api := &botAPI{base: server.URL + "/bot-test/", client: server.Client()}
	meta := func(context.Context, int) (*types.File, error) {
		f.reads++
		if f.failRead {
			return nil, errors.New("metadata unavailable")
		}
		return &types.File{ID: 42, DCID: 4, FileSize: 4 << 30, FileName: "A <film> & friends.mp4", MimeType: "video/mp4", Location: &tg.InputDocumentFileLocation{ID: 42}}, nil
	}
	m := newCommands(api, zap.NewNop(), "ExampleBot", Status{Started: time.Now(), Accounts: func() []bot.AccountStatus {
		return []bot.AccountStatus{{Username: "main", State: "Online"}, {Username: "helper", State: "Online"}, {State: "Connecting"}, {State: "Retrying"}}
	}, Version: "test"}, publisher(api, meta, func(*types.File) { f.primes++ }))
	return m, f
}

func message(user int64, id int, text string) *chatMessage {
	return &chatMessage{ID: id, Chat: chatInfo{ID: user, Type: "private"}, From: identity{ID: user}, Text: text}
}
func dispatch(t *testing.T, m *command, msg *chatMessage) {
	t.Helper()
	if err := m.dispatch(t.Context(), telegramUpdate{Message: msg}); err != nil {
		t.Fatal(err)
	}
}

func TestEverySlashCommandGetsAFreshReply(t *testing.T) {
	m, f := fixture(t)
	for i, c := range menuCommands {
		for j, suffix := range []string{"", "@ExampleBot"} {
			id := 2*i + j + 1
			dispatch(t, m, message(41, id, "/"+c.name+suffix))
			if len(f.pageIDs) != id || f.pageIDs[id-1] != 100+id || f.replyID != id {
				t.Fatalf("/%s message %d: reply to %d, visible messages %v", c.name, id, f.replyID, f.pageIDs)
			}
		}
		if c.name == "help" {
			for _, command := range menuCommands {
				if !strings.Contains(f.last.Markdown, "/"+command.name) {
					t.Errorf("help missing /%s", command.name)
				}
			}
		}
	}
	if len(f.registered) != len(menuCommands) {
		t.Fatalf("wrong registered menu: %v", f.registered)
	}
	dispatch(t, m, message(41, 20, "/unknown"))
	if f.replyID != 20 || !strings.Contains(f.last.HTML, "Unknown command") {
		t.Fatal("missing reply for unknown command")
	}
}

func TestButtonsEditTheTappedReplyAndRecoverDeletedMessages(t *testing.T) {
	m, f := fixture(t)
	dispatch(t, m, message(41, 1, "/start"))
	dispatch(t, m, message(41, 2, "/help"))
	tapped := f.pageIDs[0]
	q := click{from: 41, chat: 41, messageID: tapped, query: "q", data: "fsb:ping", private: true}
	before := len(f.methods)
	if err := m.handleClick(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.methods[before:], []string{"answerCallbackQuery", "getMe", "editMessageText"}) || f.pageIDs[2] != tapped || !strings.Contains(f.last.HTML, " ms</b>") {
		t.Fatalf("ping flow %v %q", f.methods[before:], f.last.HTML)
	}
	q.data = "fsb:refresh/bots"
	f.editFailure = "Bad Request: message is not modified"
	before = len(f.methods)
	if err := m.handleClick(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.methods[before:], []string{"answerCallbackQuery", "editMessageText"}) || f.toast == "" {
		t.Fatal("refresh should acknowledge the tap and edit just once")
	}
	f.editFailure = "Bad Request: message to edit not found"
	before = len(f.methods)
	if err := m.handleClick(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.methods[before:], []string{"answerCallbackQuery", "editMessageText", "sendRichMessage"}) || f.replyID != tapped || !strings.Contains(f.last.HTML, "Streaming accounts") {
		t.Fatal("deleted reply was not replaced with the requested view")
	}
}

func TestAdminOnlyPrivateInputAndCallbacks(t *testing.T) {
	m, f := fixture(t)
	file := message(42, 12, "")
	file.Document = new(struct{})
	dispatch(t, m, file)
	g := message(41, 12, "/start")
	g.Chat = chatInfo{ID: -100001, Type: "supergroup"}
	dispatch(t, m, g)
	dispatch(t, m, message(41, 20, "/start@DifferentBot"))
	if len(f.methods) != 0 {
		t.Fatal(f.methods)
	}
	for i, text := range []string{"/start", "/help", "/ping", "/link"} {
		request := message(42, 13+i, text)
		request.Reply = file
		dispatch(t, m, request)
		if f.replyID != request.ID || !strings.Contains(f.last.HTML, "Private bot") || strings.Contains(f.last.HTML, "tg-button") {
			t.Fatal("expected a private-access reply without admin controls")
		}
	}
	for _, q := range []click{
		{from: 42, chat: 42, messageID: 10, private: true}, {from: 41, chat: 55, messageID: 10, private: true}, {from: 41, chat: 41, messageID: 10, private: false},
	} {
		q.query = "q"
		q.data = "fsb:status"
		if err := m.handleClick(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if f.forwards != 0 || f.reads != 0 || f.primes != 0 || len(f.registered) != 0 || len(f.pageIDs) != 4 {
		t.Fatal("restricted operation reached Telegram")
	}
}

func TestFileCardForwardRecoveryAndRecentHistory(t *testing.T) {
	m, f := fixture(t)
	msg := message(41, 7, "")
	msg.Video = new(struct{})
	f.failRead = true
	dispatch(t, m, msg)
	if f.forwards != 1 || f.replyID != msg.ID || !strings.Contains(f.last.HTML, "Couldn’t create") {
		t.Fatal(f.methods)
	}
	f.failRead = false
	request := message(41, 8, "/link")
	request.Reply = msg
	dispatch(t, m, request)
	if f.forwards != 1 || f.primes != 1 || f.replyID != 8 || !strings.Contains(f.last.HTML, "A &lt;film&gt; &amp; friends.mp4") || !strings.Contains(f.last.HTML, "4.0 GiB") || !strings.Contains(f.last.HTML, "type=\"copy_text\"") || !strings.Contains(f.last.HTML, "&amp;d=true") {
		t.Fatalf("%v %s", f.methods, f.last.HTML)
	}
	cardID := f.pageIDs[len(f.pageIDs)-1]
	request.ID = 9
	dispatch(t, m, request)
	if f.replyID != 9 || f.pageIDs[len(f.pageIDs)-1] == cardID || f.forwards != 1 || f.reads != 2 {
		t.Fatal("repeat /link must reply to the new command using the existing file")
	}
	before := len(f.pageIDs)
	dispatch(t, m, msg)
	if len(f.pageIDs) != before || f.forwards != 1 {
		t.Fatal("duplicate update created another file")
	}
	dispatch(t, m, message(41, 10, "/recent"))
	if !strings.Contains(f.last.HTML, "fsb:file/601") {
		t.Fatal(f.last)
	}
	recentID := f.pageIDs[len(f.pageIDs)-1]
	if err := m.handleClick(t.Context(), click{from: 41, chat: 41, messageID: recentID, query: "q", data: "fsb:file/601", private: true}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.last.HTML, "/stream/601?hash=") || f.pageIDs[len(f.pageIDs)-1] != recentID {
		t.Fatal(f.last)
	}
	dispatch(t, m, message(55, 8, "/recent"))
	if strings.Contains(f.last.HTML, "film") {
		t.Fatal("history leaked across admins")
	}
	for id := 20; id < 20+recentLimit+2; id++ {
		f := message(41, id, "")
		f.Document = new(struct{})
		dispatch(t, m, f)
	}
	if len(m.chats[41].recent) != recentLimit || m.chats[41].recent[0].sourceID != 20+recentLimit+1 {
		t.Fatal("unbounded or unordered history")
	}
	if strings.Contains(recentPage(m.chats[41].recent).HTML, "fsb:file/601\"") {
		t.Fatal("stale entry visible")
	}
}

func TestPollingDecodesUpdatesAndAdvancesOffset(t *testing.T) {
	m, f := fixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	turn, ready := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var args struct {
			Offset, Timeout, Limit int
			Allowed                []string `json:"allowed_updates"`
		}
		if err := json.NewDecoder(r.Body).Decode(&args); err != nil {
			t.Error(err)
		}
		turn++
		if args.Limit != 4 || !reflect.DeepEqual(args.Allowed, []string{"message", "callback_query"}) {
			t.Errorf("unbounded or wrong poll: %+v", args)
		}
		if turn == 1 {
			if args.Offset != 0 || args.Timeout != 0 {
				t.Error("initial poll is not immediate")
			}
			fmt.Fprint(w, `{"ok":true,"result":[
				{"update_id":91,"message":{"message_id":4,"from":{"id":41},"chat":{"id":41,"type":"private"},"text":"/start"}},
				{"update_id":92,"message":{"message_id":5,"from":{"id":41},"chat":{"id":41,"type":"private"},"text":"/start"}},
				{"update_id":93,"callback_query":{"id":"q","data":"fsb:help","from":{"id":41},"message":{"message_id":101,"chat":{"id":41,"type":"private"}}}}]}`)
		} else {
			if args.Offset != 94 || args.Timeout != 25 {
				t.Errorf("invalid next poll %+v", args)
			}
			cancel()
		}
	}))
	defer server.Close()
	m.poll(ctx, &botAPI{client: server.Client(), base: server.URL + "/"}, func() { ready++ })
	if ready != 1 || !reflect.DeepEqual(f.pageIDs, []int{101, 102, 101}) || f.replyID != 5 {
		t.Fatalf("ready=%d, message IDs=%v, reply to=%d", ready, f.pageIDs, f.replyID)
	}
}

func TestFileCardRetryAndNavigation(t *testing.T) {
	m, api := fixture(t)
	file := message(41, 7, "")
	file.Document = new(struct{})
	api.sendFailure = "temporarily unavailable"
	if err := m.dispatch(t.Context(), telegramUpdate{Message: file}); err == nil {
		t.Fatal("expected a failed delivery")
	}
	retry := message(41, 8, "/link")
	retry.Reply = file
	dispatch(t, m, retry)
	cardID := api.pageIDs[len(api.pageIDs)-1]
	if !m.chats[41].recent[0].delivered || api.forwards != 1 || !strings.Contains(api.last.HTML, "fsb:open/start") {
		t.Fatal("retry lost the original forward or file card")
	}
	m.chats[41] = new(adminChat) // An older file card still works after a process restart.
	if err := m.handleClick(t.Context(), click{from: 41, chat: 41, messageID: cardID, private: true, query: "q", data: "fsb:open/start"}); err != nil {
		t.Fatal(err)
	}
	menu := api.pageIDs[len(api.pageIDs)-1]
	if menu == cardID || api.replyID != cardID || !strings.Contains(api.last.HTML, "File Stream") {
		t.Fatal("file card was overwritten by a menu")
	}
	dispatch(t, m, message(41, 9, "/help"))
	if api.pageIDs[len(api.pageIDs)-1] == menu || api.replyID != 9 {
		t.Fatal("/help did not get a fresh reply")
	}
}

func TestMenuReadsCurrentHelperStatus(t *testing.T) {
	m, api := fixture(t)
	accounts := []bot.AccountStatus{{Username: "main", State: "Online"}, {State: "Retrying"}}
	m.status.Accounts = func() []bot.AccountStatus { return accounts }
	dispatch(t, m, message(41, 1, "/status"))
	if !strings.Contains(api.last.HTML, "1 of 2 online") {
		t.Fatal(api.last)
	}
	dispatch(t, m, message(41, 2, "/bots"))
	if !strings.Contains(api.last.HTML, "Retrying") {
		t.Fatal(api.last)
	}
	accounts[1] = bot.AccountStatus{Username: "recovered", State: "Online"}
	dispatch(t, m, message(41, 3, "/bots"))
	if !strings.Contains(api.last.HTML, "@recovered") || strings.Contains(api.last.HTML, "Retrying") {
		t.Fatal(api.last)
	}
	dispatch(t, m, message(41, 4, "/status"))
	if !strings.Contains(api.last.HTML, "2 of 2 online") {
		t.Fatal(api.last)
	}
}

func TestFileCardOffersTheRightLinksForEachAction(t *testing.T) {
	const base = "https://files.example/stream/7?hash=abc123"
	for _, tc := range []struct{ mime, label string }{
		{"video/mp4", "Copy play link"}, {"audio/ogg", "Copy play link"},
		{"application/pdf", "Copy preview link"}, {"application/zip", "Copy file link"},
	} {
		card := filePage(fileLink{name: "sample", mime: tc.mime, url: base}, false).HTML
		if !strings.Contains(card, `type="copy_text" text="`+base+`">`+tc.label) ||
			!strings.Contains(card, `type="copy_text" text="`+base+`&amp;d=true">Copy download link`) {
			t.Fatalf("wrong copy actions for %s: %s", tc.mime, card)
		}
	}
	url := base + strings.Repeat("x", 256-len(base))
	card := filePage(fileLink{name: "long URL", mime: "video/mp4", url: url}, false).HTML
	if strings.Count(card, `type="copy_text"`) != 1 || !strings.Contains(card, "<code>"+url+"&amp;d=true</code>") {
		t.Fatal("a download URL over Telegram’s copy-button limit must remain available as text")
	}
}
