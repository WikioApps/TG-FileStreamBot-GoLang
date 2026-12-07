package commands

import (
	"fmt"
	"html"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"EverythingSuckz/fsb/config"
	"EverythingSuckz/fsb/internal/bot"
	"EverythingSuckz/fsb/internal/types"
	"EverythingSuckz/fsb/internal/utils"
)

const recentLimit = 8

var menuCommands = []struct{ name, description string }{
	{"start", "Open the home screen"},
	{"link", "Get a link for a file"},
	{"recent", "Reopen recent file links"},
	{"help", "Learn how to play and share files"},
	{"status", "Check the streaming service"},
	{"bots", "See the streaming accounts"},
	{"ping", "Measure Telegram latency"},
	{"about", "See the version and access rules"},
}

type Status struct {
	Accounts func() []bot.AccountStatus
	Started  time.Time
	Version  string
}

type fileLink struct {
	sourceID, logID, cardID int
	name, mime, url         string
	size                    int64
}

func newFileLink(sourceID, logID int, f *types.File) fileLink {
	name := strings.Join(strings.FieldsFunc(f.FileName, func(r rune) bool { return unicode.IsControl(r) }), " ")
	if strings.TrimSpace(name) == "" {
		name = "Telegram file"
	}
	return fileLink{
		sourceID: sourceID, logID: logID, name: truncate(name, 180), mime: f.ContentType(), size: f.FileSize,
		url: fmt.Sprintf("%s/stream/%d?hash=%s", strings.TrimRight(config.ValueOf.Host, "/"), logID, utils.GetShortHash(utils.FileHash(f))),
	}
}

func truncate(s string, limit int) string {
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	return string([]rune(s)[:limit-1]) + "…"
}

func fileSize(n int64) string {
	for _, unit := range []struct {
		size int64
		name string
	}{{1 << 30, "GiB"}, {1 << 20, "MiB"}, {1 << 10, "KiB"}} {
		if n >= unit.size {
			return strconv.FormatFloat(float64(n)/float64(unit.size), 'f', 1, 64) + " " + unit.name
		}
	}
	return fmt.Sprintf("%d B", n)
}

type page struct {
	HTML     string `json:"html,omitempty"`
	Markdown string `json:"markdown,omitempty"`
}

func button(kind, attr, value, label, style string) string {
	styleAttr := ""
	if style != "" {
		styleAttr = ` style="` + style + `"`
	}
	return `<tg-button type="` + kind + `" ` + attr + `="` + html.EscapeString(value) + `"` + styleAttr + `>` + html.EscapeString(label) + `</tg-button>`
}

func nav(target, label string) string {
	return button("callback_data", "data", "fsb:"+target, label, "")
}

func row(buttons ...string) string {
	if len(buttons) == 0 {
		return ""
	}
	return "\n\n" + `<tg-button-row>` + strings.Join(buttons, "") + `</tg-button-row>`
}

func homeButton() string { return nav("start", "Home") }

func homePage() page {
	return page{HTML: "<h2>File Stream</h2><p>Send or forward a file here to create a link. Video and audio files also get a playback button.</p>" +
		row(button("callback_data", "data", "fsb:link", "Create a link", "primary"), nav("recent", "Recent files")) +
		row(nav("help", "Help"), nav("status", "Status"), nav("ping", "Ping")) + row(nav("about", "About"))}
}

func helpPage() page {
	var commands strings.Builder
	for _, c := range menuCommands {
		commands.WriteString("<p><code>/" + c.name + "</code> · " + html.EscapeString(c.description) + "</p>")
	}
	return page{Markdown: "## Play and share\n\n1. Send or forward a file in this chat.\n2. Tap **Play** to stream media, or **Download** to save a file.\n3. Use **Copy link** to share it or paste it into a player.\n\n<details><summary>Who can open my link?</summary>Anyone who has the link can open it as long as the stored message exists and the service is online. Only your configured admins can create links.</details>\n\n<details><summary>All commands</summary>" + commands.String() + "</details>" +
		row(nav("link", "Create a link"), nav("recent", "Recent files")) + row(homeButton())}
}

func linkPage() page {
	return page{HTML: "<h2>Create a link</h2><p>Send a file here, or reply to a file in this chat with <code>/link</code>. Forward an existing Telegram file to skip uploading it again.</p>" +
		row(nav("recent", "Recent files"), homeButton())}
}

func aboutPage(s Status) page {
	return page{HTML: "<h2>File Stream</h2><p>Version " + html.EscapeString(s.Version) + " · Go</p><p>Your files stay in the Telegram storage channel. Only approved admins can submit files. Anyone with a link can use it.</p>" +
		row(nav("help", "Help"), homeButton())}
}

func statusPage(s Status) page {
	uptime := max(time.Duration(0), time.Since(s.Started)).Truncate(time.Second)
	c := config.ValueOf
	accounts := s.Accounts()
	online := 0
	for _, a := range accounts {
		if a.State == "Online" {
			online++
		}
	}
	return page{HTML: fmt.Sprintf("<h2>Service status</h2><ul><li><b>Streaming accounts</b> · %d of %d online</li><li><b>Uptime</b> · %s</li><li><b>Download workers</b> · %d</li><li><b>Prefetch window</b> · %d blocks</li></ul>", online, len(accounts), uptime, c.StreamConcurrency, c.StreamBufferCount) +
		row(nav("bots", "View bots"), nav("ping", "Ping"), nav("status", "Refresh")) + row(homeButton())}
}

func botsPage(s Status) page {
	var b strings.Builder
	b.WriteString("<h2>Streaming accounts</h2>")
	for i, account := range s.Accounts() {
		role := "Main bot"
		if i > 0 {
			role = fmt.Sprintf("Helper %d", i)
		}
		label := account.State
		if account.Username != "" {
			label = "@" + account.Username + " · " + label
		}
		b.WriteString("<p><b>" + role + "</b> · " + html.EscapeString(label) + "</p>")
	}
	b.WriteString(row(nav("bots", "Refresh"), nav("status", "Status"), homeButton()))
	return page{HTML: b.String()}
}

func pingPage(elapsed time.Duration, err error) page {
	line := fmt.Sprintf("<b>%d ms</b> round trip from this server to Telegram.", max(int64(1), elapsed.Milliseconds()))
	if err != nil {
		line = "Telegram did not answer the latency check. You can try again."
	}
	return page{HTML: "<h2>Telegram ping</h2><p>" + line + "</p>" + row(nav("ping", "Check again"), nav("status", "Status"), homeButton())}
}

func recentPage(files []fileLink) page {
	var b strings.Builder
	b.WriteString("<h2>Recent files</h2>")
	visible := false
	for _, f := range files {
		if f.url != "" {
			visible = true
			break
		}
	}
	if !visible {
		b.WriteString("<p>Files you link during this session will appear here.</p>")
	} else {
		b.WriteString("<p>Choose a file to reopen its links.</p>")
		for _, f := range files {
			if f.url == "" {
				continue
			}
			b.WriteString(row(nav("file/"+strconv.Itoa(f.logID), truncate(f.name, 42)+" · "+fileSize(f.size))))
		}
	}
	b.WriteString(row(nav("link", "Create a link"), homeButton()))
	return page{HTML: b.String()}
}

func filePage(f fileLink, inMenu bool) page {
	action := ""
	switch {
	case strings.HasPrefix(f.mime, "video/"), strings.HasPrefix(f.mime, "audio/"):
		action = "Play"
	case strings.HasPrefix(f.mime, "image/"), f.mime == "application/pdf":
		action = "Preview"
	}
	body := "<h2>" + html.EscapeString(f.name) + "</h2><p>" + fileSize(f.size) + " · " + html.EscapeString(f.mime) + "</p>"
	download := f.url + "&d=true"
	// Telegram rejects URL buttons for localhost. Keep the full link copyable there.
	u, _ := url.Parse(f.url)
	if u != nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && !strings.EqualFold(u.Hostname(), "localhost") && !net.ParseIP(u.Hostname()).IsLoopback() {
		if action != "" {
			body += row(button("url", "url", f.url, action, "primary"), button("url", "url", download, "Download", ""))
		} else {
			body += row(button("url", "url", download, "Download", "primary"))
		}
	}
	var actions []string
	if utf8.RuneCountInString(f.url) <= 256 {
		actions = append(actions, button("copy_text", "text", f.url, "Copy link", ""))
	} else {
		body += "<p><code>" + html.EscapeString(f.url) + "</code></p>"
	}
	if inMenu {
		body += row(actions...) + row(nav("recent", "Recent files"), homeButton())
	} else {
		body += row(append(actions, nav("open/start", "Menu"))...)
	}
	return page{HTML: body}
}

func notice(title, body string) page {
	return page{HTML: "<h2>" + html.EscapeString(title) + "</h2><p>" + html.EscapeString(body) + "</p>" + row(nav("help", "Help"), homeButton())}
}
