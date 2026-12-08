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
	sourceID, logID int
	delivered       bool
	name, mime, url string
	size            int64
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
	return page{HTML: "<h2>File Stream</h2><p>Send or forward a file here. You’ll get a download link and, for video or audio, a Play button.</p>" +
		row(button("callback_data", "data", "fsb:recent", "Recent files", "primary"), nav("link", "How to add files")) +
		row(nav("bots", "Bot accounts"), nav("status", "Service status")) +
		row(nav("help", "Help"), nav("ping", "Ping"))}
}

func helpPage() page {
	var commands strings.Builder
	for _, c := range menuCommands {
		commands.WriteString("<p>/" + c.name + " · " + html.EscapeString(c.description) + "</p>")
	}
	return page{Markdown: "## Play, download and share\n\n1. Send or forward a file in this chat.\n2. Tap **Play** to watch or listen, or **Download** to save a copy.\n3. Choose **Copy play link** for an external player or **Copy download link** for a download manager.\n\n<details><summary>Who can open my links?</summary>Anyone with a link can open it while the service is online and the file is in your storage channel. Only approved admins can create links.</details>\n\n<details><summary>All commands</summary>" + commands.String() + "</details>" +
		row(nav("recent", "Recent files"), nav("link", "How to add files")) + row(nav("about", "About"), homeButton())}
}

func linkPage() page {
	return page{HTML: "<h2>Link a file</h2><p><b>New file</b> · Attach a file in this chat, or forward one from Telegram.</p><p><b>Already sent it?</b> Reply to your original file with /link to get its links again.</p>" +
		row(nav("recent", "Recent files"), homeButton())}
}

func aboutPage(s Status) page {
	return page{HTML: "<h2>About File Stream</h2><p>Version <b>" + html.EscapeString(s.Version) + "</b></p><p>Files stay in your Telegram storage channel. Only approved admins can create links. Anyone you share a link with can play or download the file.</p>" +
		row(nav("status", "Service status"), homeButton())}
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
	return page{HTML: fmt.Sprintf("<h2>Service status</h2><p><b>%d of %d online</b> · Streaming accounts</p><p>Uptime · %s</p><details><summary>Download settings</summary><p>Concurrent requests to Telegram · %d<br>Prefetch window · %d blocks</p></details>", online, len(accounts), uptime, c.StreamConcurrency, c.StreamBufferCount) +
		row(nav("bots", "Bot accounts"), nav("refresh/status", "Refresh")) + row(nav("ping", "Ping"), homeButton())}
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
	b.WriteString(row(nav("refresh/bots", "Refresh"), nav("status", "Service status")) + row(homeButton()))
	return page{HTML: b.String()}
}

func pingPage(elapsed time.Duration, err error) page {
	line := fmt.Sprintf("<b>%d ms</b> round trip from this server to Telegram.", max(int64(1), elapsed.Milliseconds()))
	if err != nil {
		line = "Telegram did not answer the latency check. You can try again."
	}
	return page{HTML: "<h2>Telegram ping</h2><p>" + line + "</p>" + row(nav("refresh/ping", "Check again"), nav("status", "Service status")) + row(homeButton())}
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
		b.WriteString("<p>No files linked this session. Send or forward a file here to add it.</p>")
	} else {
		b.WriteString("<p>Choose a file to reopen its links. The newest is first.</p>")
		for _, f := range files {
			if f.url == "" {
				continue
			}
			b.WriteString(row(nav("file/"+strconv.Itoa(f.logID), truncate(f.name, 42)+" · "+fileSize(f.size))))
		}
	}
	b.WriteString(row(nav("link", "How to add files"), homeButton()))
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
	linkName := "File link"
	if action != "" {
		linkName = action + " link"
	}
	var copyButtons []string
	for _, link := range []struct{ name, url string }{{linkName, f.url}, {"Download link", download}} {
		if utf8.RuneCountInString(link.url) > 256 {
			body += "<p><b>" + link.name + "</b><br><code>" + html.EscapeString(link.url) + "</code></p>"
			continue
		}
		copyButtons = append(copyButtons, button("copy_text", "text", link.url, "Copy "+strings.ToLower(link.name), ""))
	}
	body += row(copyButtons...)
	if inMenu {
		body += row(nav("recent", "Recent files"), homeButton())
	} else {
		body += row(nav("open/recent", "Recent files"), nav("open/start", "Menu"))
	}
	return page{HTML: body}
}

func notice(title, body string) page {
	return page{HTML: "<h2>" + html.EscapeString(title) + "</h2><p>" + html.EscapeString(body) + "</p>" + row(nav("help", "Help"), homeButton())}
}
