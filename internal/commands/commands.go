package commands

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"EverythingSuckz/fsb/config"
	"go.uber.org/zap"
)

var errPanelGone = errors.New("menu message no longer editable")

type adminChat struct {
	mu            sync.Mutex
	menuID        int
	registered    bool
	registerAfter time.Time
	recent        []fileLink // newest first, scalar fields only
}

type command struct {
	api      *botAPI
	log      *zap.Logger
	chats    map[int64]*adminChat
	status   Status
	publish  func(context.Context, int64, int, int) (fileLink, error)
	username string
}

func newCommands(api *botAPI, log *zap.Logger, username string, status Status, publish func(context.Context, int64, int, int) (fileLink, error)) *command {
	c := &command{api: api, log: log.Named("commands"), username: username, status: status, publish: publish, chats: make(map[int64]*adminChat)}
	for _, id := range config.ValueOf.AllowedUsers {
		c.chats[id] = new(adminChat)
	}
	return c
}

type incoming struct {
	from, chat     int64
	id, replyFile  int
	text           string
	private, media bool
}

func commandName(text, username string) (name string, addressed bool) {
	words := strings.Fields(text)
	if len(words) == 0 || !strings.HasPrefix(words[0], "/") {
		return "", true
	}
	name, target, hasTarget := strings.Cut(strings.TrimPrefix(words[0], "/"), "@")
	return strings.ToLower(name), !hasTarget || strings.EqualFold(username, target)
}

func (m *command) handleMessage(ctx context.Context, in incoming) error {
	if !in.private || in.from != in.chat || in.from == 0 || in.id <= 0 {
		return nil
	}
	name, addressed := commandName(in.text, m.username)
	if !addressed {
		return nil
	}
	s := m.chats[in.from]
	if s == nil {
		if name == "start" {
			_, err := m.api.send(ctx, in.chat, in.id, page{HTML: "<h2>Private bot</h2><p>Only the configured admins can create links. You can open any file link an admin shares with you.</p>"})
			return err
		}
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Keep registration out of the path to Telegram's first visible reply.
	defer func() {
		if !s.registered && !time.Now().Before(s.registerAfter) {
			if err := m.api.register(ctx, in.chat); err != nil {
				s.registerAfter = time.Now().Add(5 * time.Minute)
				m.log.Warn("Could not register the admin menu", zap.Error(err))
			} else {
				s.registered = true
			}
		}
	}()
	if in.media || name == "link" && in.replyFile != 0 {
		source := in.id
		if !in.media {
			source = in.replyFile
		}
		return m.handleFile(ctx, s, in.chat, in.id, source, in.media)
	}
	p := m.screen(ctx, s, name)
	return m.showMenu(ctx, s, in.chat, p)
}

func (m *command) handleFile(ctx context.Context, s *adminChat, chat int64, requestID, sourceID int, newUpload bool) error {
	knownID := 0
	for i, f := range s.recent {
		if f.sourceID != sourceID {
			continue
		}
		if f.url == "" {
			knownID = f.logID
			s.recent = slices.Delete(s.recent, i, i+1)
			break
		}
		if f.cardID == 0 {
			return m.sendCard(ctx, s, chat, requestID, f)
		}
		if newUpload {
			return nil
		}
		return m.showMenu(ctx, s, chat, filePage(f, true))
	}
	f, err := m.publish(ctx, chat, sourceID, knownID)
	// Keep the channel ID even if the metadata RPC fails. A retry can finish
	// the original forward without adding another message to the storage channel.
	if f.logID != 0 {
		s.recent = slices.Insert(s.recent, 0, f)
		if len(s.recent) > recentLimit {
			clear(s.recent[recentLimit:])
			s.recent = s.recent[:recentLimit]
		}
	}
	if err != nil {
		m.log.Warn("File link creation failed", zap.Int("sourceMessage", sourceID), zap.Error(err))
		return m.showMenu(ctx, s, chat, notice("Couldn’t create this link", "Check that the main bot can post in the storage channel and the file allows forwarding. Then reply /link to the file to try again."))
	}
	return m.sendCard(ctx, s, chat, requestID, f)
}

func (m *command) sendCard(ctx context.Context, s *adminChat, chat int64, replyTo int, f fileLink) error {
	id, err := m.api.send(ctx, chat, replyTo, filePage(f, false))
	if err == nil {
		for i := range s.recent {
			if s.recent[i].logID == f.logID {
				s.recent[i].cardID = id
				break
			}
		}
	}
	return err
}

func (m *command) showMenu(ctx context.Context, s *adminChat, chat int64, p page) error {
	if s.menuID != 0 {
		err := m.api.edit(ctx, chat, s.menuID, p)
		if !errors.Is(err, errPanelGone) {
			return err
		}
		s.menuID = 0
	}
	id, err := m.api.send(ctx, chat, 0, p)
	if err == nil {
		s.menuID = id
	}
	return err
}

type click struct {
	query, data string
	from, chat  int64
	messageID   int
	private     bool
}

func (m *command) handleClick(ctx context.Context, q click) error {
	s := m.chats[q.from]
	if !q.private || q.chat != q.from || s == nil || q.messageID <= 0 || !strings.HasPrefix(q.data, "fsb:") {
		return m.api.answer(ctx, q.query, "This menu is available in the admin’s private chat.")
	}
	// Clear the client's progress indicator before a latency probe or file lookup.
	if err := m.api.answer(ctx, q.query, ""); err != nil {
		m.log.Debug("Callback acknowledgement failed", zap.Error(err))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	name := strings.TrimPrefix(q.data, "fsb:")
	// A durable file card can open the admin panel, including after a restart.
	if target, ok := strings.CutPrefix(name, "open/"); ok {
		return m.showMenu(ctx, s, q.chat, m.screen(ctx, s, target))
	}
	if s.menuID != 0 && s.menuID != q.messageID {
		// Old keyboards can survive a restart. Update the clicked message in
		// place while keeping subsequent slash commands on the latest panel.
		return m.api.edit(ctx, q.chat, q.messageID, m.screen(ctx, s, name))
	}
	s.menuID = q.messageID
	return m.showMenu(ctx, s, q.chat, m.screen(ctx, s, name))
}

func (m *command) screen(ctx context.Context, s *adminChat, name string) page {
	switch name {
	case "start", "menu":
		return homePage()
	case "help":
		return helpPage()
	case "link":
		return linkPage()
	case "recent":
		return recentPage(s.recent)
	case "about":
		return aboutPage(m.status)
	case "status":
		return statusPage(m.status)
	case "bots":
		return botsPage(m.status)
	case "ping":
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		start := time.Now()
		err := m.api.ping(ctx)
		return pingPage(time.Since(start), err)
	}
	if raw, ok := strings.CutPrefix(name, "file/"); ok {
		id, err := strconv.Atoi(raw)
		if err == nil {
			for _, f := range s.recent {
				if f.logID == id && f.url != "" {
					return filePage(f, true)
				}
			}
		}
		return page{HTML: "<h2>File history</h2><p>This file is outside the current session’s recent list. Its original file card still has the link.</p>" + row(nav("recent", "Recent files"), homeButton())}
	}
	if name == "" {
		return notice("Send a file", "Send or forward a video, audio file, photo, or document. For instructions, open Help.")
	}
	return notice("Unknown command", "Open Help for instructions, or use the command menu for available actions.")
}
