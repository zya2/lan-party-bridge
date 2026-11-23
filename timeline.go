package main

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	maxTimelineEvents = 200
	maxGameServers    = 100
)

type timelineEvent struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	Text string    `json:"text"`
}

func (a *app) loadTimeline() {
	b, err := os.ReadFile(a.timelinePath)
	if err != nil {
		if !os.IsNotExist(err) {
			a.logf("timeline load failed: %v", err)
		}
		return
	}
	var items []timelineEvent
	if err := json.Unmarshal(b, &items); err != nil {
		a.logf("timeline JSON invalid: %v", err)
		return
	}
	if len(items) > maxTimelineEvents {
		items = items[len(items)-maxTimelineEvents:]
	}
	a.timeline = items
}

func (a *app) saveTimelineLocked() error {
	b, err := json.MarshalIndent(a.timeline, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(a.timelinePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp := a.timelinePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, a.timelinePath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (a *app) recordEvent(kind, text string) {
	kind = truncateText(strings.TrimSpace(kind), 40)
	text = truncateText(strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(text, "\r", " "), "\n", " ")), 240)
	if kind == "" || text == "" {
		return
	}
	a.mu.Lock()
	a.timeline = append(a.timeline, timelineEvent{At: time.Now(), Kind: kind, Text: text})
	if len(a.timeline) > maxTimelineEvents {
		a.timeline = append([]timelineEvent(nil), a.timeline[len(a.timeline)-maxTimelineEvents:]...)
	}
	err := a.saveTimelineLocked()
	a.mu.Unlock()
	if err != nil {
		a.logf("timeline save failed: %v", err)
	}
}

func (a *app) recentTimeline(limit int) []timelineEvent {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if limit < 0 {
		limit = 0
	}
	start := len(a.timeline) - limit
	if start < 0 {
		start = 0
	}
	out := make([]timelineEvent, len(a.timeline)-start)
	copy(out, a.timeline[start:])
	return out
}

func (a *app) timelinePage(w http.ResponseWriter, r *http.Request) {
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			http.Error(w, "limit must be a positive integer", http.StatusBadRequest)
			return
		}
		limit = n
		if limit > maxTimelineEvents {
			limit = maxTimelineEvents
		}
	}
	data := struct {
		CharsetLabel string
		CharsetLinks []charsetLink
		Notice       string
		Events       []timelineEvent
	}{charsetLabel(resolvedCharset(charsetChoice(r), r.UserAgent())), makeCharsetLinks(r), a.getNotice(), a.recentTimeline(limit)}
	if err := writeHTML(w, r, timelineHTML, data); err != nil {
		a.logf("render timeline: %v", err)
	}
}

var timelineHTML = template.Must(template.New("timeline-page").Parse(`<!doctype html><html><head><meta charset="{{.CharsetLabel}}"><title>LAN timeline</title></head><body>{{if .Notice}}<table width="100%" border="1"><tr><td><b>Notice:</b> {{.Notice}}</td></tr></table>{{end}}<h1>LAN timeline</h1><p><a href="/">Portal</a> | <a href="/plain/timeline">Plain text</a></p><p>Latest events (up to 200 retained). Encoding: {{range .CharsetLinks}}<a href="{{.URL}}">{{.Label}}</a> {{end}}</p><table border="1" cellpadding="4"><tr><th>Time</th><th>Event</th><th>Details</th></tr>{{range .Events}}<tr><td>{{.At.Format "2006-01-02 15:04:05"}}</td><td>{{.Kind}}</td><td>{{.Text}}</td></tr>{{else}}<tr><td colspan="3">No events yet.</td></tr>{{end}}</table></body></html>`))

func validServerAddress(raw string) bool {
	host, portText, err := net.SplitHostPort(raw)
	if err != nil || strings.TrimSpace(host) == "" {
		return false
	}
	port, err := strconv.Atoi(portText)
	return err == nil && port >= 1 && port <= 65535
}

func (a *app) monitorServers() {
	a.checkServerStatuses()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		a.checkServerStatuses()
	}
}

func (a *app) checkServerStatuses() {
	a.mu.RLock()
	servers := append([]gameServer(nil), a.servers...)
	a.mu.RUnlock()
	if len(servers) == 0 {
		return
	}
	type result struct {
		server gameServer
		status string
	}
	jobs := make(chan gameServer)
	results := make(chan result, len(servers))
	workers := 16
	if workers > len(servers) {
		workers = len(servers)
	}
	for i := 0; i < workers; i++ {
		go func() {
			for server := range jobs {
				results <- result{server: server, status: probeServer(server.Address)}
			}
		}()
	}
	go func() {
		for _, server := range servers {
			jobs <- server
		}
		close(jobs)
	}()
	for range servers {
		res := <-results
		changed, previous := false, ""
		a.mu.Lock()
		for i := range a.servers {
			if a.servers[i].ID == res.server.ID {
				previous = a.servers[i].Status
				if previous != res.status {
					a.servers[i].Status = res.status
					changed = true
				}
				break
			}
		}
		a.mu.Unlock()
		if changed {
			a.recordEvent("SERVER STATUS", fmt.Sprintf("%s (%s): %s -> %s", res.server.Name, res.server.Address, previous, res.status))
		}
	}
}

func probeServer(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "OFFLINE"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return "OFFLINE"
	}
	for _, entry := range ips {
		ip := entry.IP
		if !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
			continue
		}
		dialer := net.Dialer{Timeout: 700 * time.Millisecond}
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			_ = conn.Close()
			return "ONLINE"
		}
	}
	return "OFFLINE"
}
