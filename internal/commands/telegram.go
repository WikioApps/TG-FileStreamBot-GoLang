package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"go.uber.org/zap"
)

// Bot API handles only chat updates and small control messages. File bodies
// travel exclusively through the authenticated MTProto streaming accounts.
type botAPI struct {
	base   string
	client *http.Client
}

func newAPI(token string) *botAPI {
	return &botAPI{base: "https://api.telegram.org/bot" + token + "/", client: &http.Client{
		Timeout:       38 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type apiError struct {
	code        int
	description string
	retry       time.Duration
}

func (e *apiError) Error() string { return fmt.Sprintf("Telegram %d: %s", e.code, e.description) }

func call[T any](ctx context.Context, api *botAPI, method string, args any) (T, error) {
	value, err := callOnce[T](ctx, api, method, args)
	var limited *apiError
	if method != "getUpdates" && errors.As(err, &limited) && limited.code == http.StatusTooManyRequests && limited.retry > 0 {
		// Telegram explicitly rejected this request. Retry once after its
		// requested delay. An ambiguous network failure must not duplicate a card.
		select {
		case <-ctx.Done():
			return value, ctx.Err()
		case <-time.After(limited.retry):
		}
		return callOnce[T](ctx, api, method, args)
	}
	return value, err
}

func callOnce[T any](ctx context.Context, api *botAPI, method string, args any) (T, error) {
	var zero T
	payload, err := json.Marshal(args)
	if err != nil {
		return zero, err
	}
	timeout := 10 * time.Second
	if method == "getUpdates" {
		timeout = 35 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.base+method, bytes.NewReader(payload))
	if err != nil {
		return zero, errors.New("invalid Telegram API endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := api.client.Do(req)
	if err != nil {
		// net/http includes the token-bearing request URL in url.Error.
		var transport *url.Error
		if errors.As(err, &transport) {
			err = transport.Err
		}
		return zero, fmt.Errorf("Telegram %s: %w", method, err)
	}
	defer resp.Body.Close()
	var result struct {
		OK          bool   `json:"ok"`
		Result      T      `json:"result"`
		Code        int    `json:"error_code"`
		Description string `json:"description"`
		Parameters  struct {
			Retry int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&result); err != nil {
		return zero, fmt.Errorf("Telegram %s returned unreadable HTTP %d", method, resp.StatusCode)
	}
	if !result.OK || resp.StatusCode != http.StatusOK {
		if result.Code == 0 {
			result.Code = resp.StatusCode
		}
		return zero, &apiError{result.Code, result.Description, time.Duration(result.Parameters.Retry) * time.Second}
	}
	return result.Result, nil
}

type messageID struct {
	ID int `json:"message_id"`
}

func (a *botAPI) send(ctx context.Context, chat int64, replyTo int, p page) (int, error) {
	args := map[string]any{"chat_id": chat, "rich_message": p}
	if replyTo != 0 {
		args["reply_parameters"] = map[string]any{"message_id": replyTo, "allow_sending_without_reply": true}
	}
	out, err := call[messageID](ctx, a, "sendRichMessage", args)
	if err == nil && out.ID <= 0 {
		err = errors.New("Telegram did not return a message ID")
	}
	return out.ID, err
}

func (a *botAPI) edit(ctx context.Context, chat int64, id int, p page) error {
	_, err := call[messageID](ctx, a, "editMessageText", map[string]any{"chat_id": chat, "message_id": id, "rich_message": p})
	var e *apiError
	if errors.As(err, &e) && e.code == 400 {
		switch msg := strings.ToLower(e.description); {
		case strings.Contains(msg, "message is not modified"):
			return nil
		case strings.Contains(msg, "message to edit not found"), strings.Contains(msg, "message can't be edited"), strings.Contains(msg, "message_id_invalid"):
			return errPanelGone
		}
	}
	return err
}

func (a *botAPI) answer(ctx context.Context, id, text string) error {
	_, err := call[bool](ctx, a, "answerCallbackQuery", map[string]any{"callback_query_id": id, "text": text})
	return err
}

func (a *botAPI) register(ctx context.Context, chat int64) error {
	list := make([]map[string]string, 0, len(menuCommands))
	for _, c := range menuCommands {
		list = append(list, map[string]string{"command": c.name, "description": c.description})
	}
	_, err := call[bool](ctx, a, "setMyCommands", map[string]any{"scope": map[string]any{"type": "chat", "chat_id": chat}, "commands": list})
	if err != nil {
		return err
	}
	_, err = call[bool](ctx, a, "setChatMenuButton", map[string]any{"chat_id": chat, "menu_button": map[string]string{"type": "commands"}})
	return err
}

func (a *botAPI) ping(ctx context.Context) error {
	_, err := call[struct{}](ctx, a, "getMe", struct{}{})
	return err
}

func (a *botAPI) forward(ctx context.Context, from int64, id int, channel int64) (int, error) {
	dest := -(1_000_000_000_000 + channel)
	msg, err := call[messageID](ctx, a, "forwardMessage", map[string]any{"chat_id": dest, "from_chat_id": from, "message_id": id, "disable_notification": true})
	if err == nil && msg.ID <= 0 {
		err = errors.New("Telegram did not return the forwarded message ID")
	}
	return msg.ID, err
}

type identity struct {
	ID    int64 `json:"id"`
	IsBot bool  `json:"is_bot"`
}
type chatInfo struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}
type chatMessage struct {
	ID                                                int          `json:"message_id"`
	From                                              identity     `json:"from"`
	Chat                                              chatInfo     `json:"chat"`
	Text                                              string       `json:"text"`
	Reply                                             *chatMessage `json:"reply_to_message"`
	Document, Video, Audio, Animation, Voice, Sticker *struct{}
	VideoNote                                         *struct{} `json:"video_note"`
	Photo                                             []struct{}
}

func (m *chatMessage) hasFile() bool {
	return m != nil && (m.Document != nil || m.Video != nil || m.Audio != nil || m.Animation != nil || m.Voice != nil || m.Sticker != nil || m.VideoNote != nil || len(m.Photo) > 0)
}

type telegramUpdate struct {
	ID       int          `json:"update_id"`
	Message  *chatMessage `json:"message"`
	Callback *struct {
		ID, Data string
		From     identity
		Message  *chatMessage
	} `json:"callback_query"`
}

func (m *command) dispatch(ctx context.Context, u telegramUpdate) error {
	if q := u.Callback; q != nil {
		event := click{query: q.ID, data: q.Data, from: q.From.ID}
		if msg := q.Message; msg != nil {
			event.chat, event.private, event.messageID = msg.Chat.ID, msg.Chat.Type == "private", msg.ID
		}
		return m.handleClick(ctx, event)
	}
	if msg := u.Message; msg != nil && !msg.From.IsBot {
		event := incoming{from: msg.From.ID, chat: msg.Chat.ID, id: msg.ID, text: msg.Text, private: msg.Chat.Type == "private", media: msg.hasFile()}
		if reply := msg.Reply; reply.hasFile() && reply.Chat.ID == msg.Chat.ID && reply.From.ID == msg.From.ID {
			event.replyFile = reply.ID
		}
		return m.handleMessage(ctx, event)
	}
	return nil
}

func (m *command) poll(ctx context.Context, api *botAPI, ready func()) {
	pollSeconds := 0
	offset := 0
	backoff := time.Second
	for ctx.Err() == nil {
		updates, err := call[[]telegramUpdate](ctx, api, "getUpdates", map[string]any{"offset": offset, "timeout": pollSeconds, "limit": 4, "allowed_updates": []string{"message", "callback_query"}})
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			delay := backoff
			var e *apiError
			if errors.As(err, &e) {
				delay = max(delay, e.retry)
			}
			m.log.Warn("Telegram update polling interrupted", zap.Error(err), zap.Duration("retryIn", delay))
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			backoff = min(30*time.Second, backoff*2)
			continue
		}
		if pollSeconds == 0 {
			ready()
			pollSeconds = 25
		}
		backoff = time.Second
		for _, u := range updates {
			if ctx.Err() != nil {
				return
			}
			if err := m.dispatch(ctx, u); err != nil {
				m.log.Warn("Could not complete Telegram interaction", zap.Int("updateID", u.ID), zap.Error(err))
			}
			offset = u.ID + 1
		}
	}
}
