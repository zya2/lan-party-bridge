package main

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type bookmark struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	URL   string `json:"url"`
}
type bookmarkView struct {
	ID          int
	Title, Href string
}
type charsetLink struct{ Label, URL string }
type accessEntry struct {
	At, Method, Path string
	Status           int
}
type statsSnapshot struct {
	Uptime                   string
	Requests, Relays, Errors uint64
	Status, Meter, ErrorRate string
	Recent                   []accessEntry
}

func (a *app) loadBookmarks() {
	b, err := os.ReadFile(a.bookmarkPath)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		a.logf("bookmark load failed: %v", err)
		return
	}
	var entries []bookmark
	if err = json.Unmarshal(b, &entries); err != nil {
		a.logf("bookmark JSON invalid: %v", err)
		return
	}
	for _, item := range entries {
		if item.Title != "" && validBookmarkTarget(item.URL) {
			a.bookmarks = append(a.bookmarks, item)
			if item.ID > a.nextBookmarkID {
				a.nextBookmarkID = item.ID
			}
		}
	}
}

func (a *app) saveBookmarksLocked() error {
	b, err := json.MarshalIndent(a.bookmarks, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(a.bookmarkPath), 0755); err != nil {
		return err
	}
	tmp := a.bookmarkPath + ".tmp"
	if err = os.WriteFile(tmp, b, 0644); err != nil {
		return err
	}
	if err = os.Rename(tmp, a.bookmarkPath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func validBookmarkTarget(raw string) bool {
	if strings.HasPrefix(raw, "/") {
		u, err := url.Parse(raw)
		return err == nil && !strings.HasPrefix(raw, "//") && !strings.Contains(raw, `\`) && u.Scheme == "" && u.Host == ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if u.Port() != "" && ((u.Scheme == "http" && u.Port() != "80") || (u.Scheme == "https" && u.Port() != "443")) && !isLocalBookmark(raw) {
		return false
	}
	return true
}

func isLocalBookmark(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || !strings.Contains(host, ".") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".lan") || strings.HasSuffix(host, ".home") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return !publicBrowserIP(ip)
	}
	return false
}

func presentBookmarks(items []bookmark) []bookmarkView {
	out := make([]bookmarkView, 0, len(items))
	for _, item := range items {
		href := item.URL
		if !strings.HasPrefix(item.URL, "/") && !isLocalBookmark(item.URL) {
			href = "/browser?" + url.Values{"url": []string{item.URL}}.Encode()
		}
		out = append(out, bookmarkView{ID: item.ID, Title: item.Title, Href: href})
	}
	return out
}

func (a *app) addBookmark(w http.ResponseWriter, r *http.Request) {
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	if !a.requireAdminPost(w, r) {
		return
	}
	title, target := strings.TrimSpace(r.FormValue("title")), strings.TrimSpace(r.FormValue("url"))
	if title == "" || len(title) > 160 || len(target) > 2048 || !validBookmarkTarget(target) {
		http.Error(w, "Enter a title and a local path or HTTP(S) URL", 400)
		return
	}
	a.mu.Lock()
	if len(a.bookmarks) >= 500 {
		a.mu.Unlock()
		http.Error(w, "Bookmark limit reached (500)", 400)
		return
	}
	a.nextBookmarkID++
	a.bookmarks = append(a.bookmarks, bookmark{ID: a.nextBookmarkID, Title: title, URL: target})
	err := a.saveBookmarksLocked()
	if err != nil {
		a.bookmarks = a.bookmarks[:len(a.bookmarks)-1]
		a.nextBookmarkID--
	}
	a.mu.Unlock()
	if err != nil {
		http.Error(w, "Could not save bookmark", 500)
		return
	}
	a.recordEvent("BOOKMARK", "Added: "+title)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) deleteBookmark(w http.ResponseWriter, r *http.Request) {
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	if !a.requireAdminPost(w, r) {
		return
	}
	id, err := strconv.Atoi(r.FormValue("id"))
	if err != nil {
		http.Error(w, "Invalid bookmark", 400)
		return
	}
	a.mu.Lock()
	old := append([]bookmark(nil), a.bookmarks...)
	removed := false
	filtered := a.bookmarks[:0]
	for _, item := range a.bookmarks {
		if item.ID != id {
			filtered = append(filtered, item)
		} else {
			removed = true
		}
	}
	a.bookmarks = filtered
	err = a.saveBookmarksLocked()
	if err != nil {
		a.bookmarks = old
	}
	a.mu.Unlock()
	if err != nil {
		http.Error(w, "Could not save bookmark", 500)
		return
	}
	if removed {
		a.recordEvent("BOOKMARK", fmt.Sprintf("Deleted bookmark %d", id))
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func makeCharsetLinks(r *http.Request) []charsetLink {
	labels := []string{"Auto", "UTF-8", "Shift_JIS", "EUC-JP"}
	choices := []string{"auto", "utf-8", "shift_jis", "euc-jp"}
	out := make([]charsetLink, 0, 4)
	for i, c := range choices {
		q := url.Values{"charset": []string{c}, "return": []string{r.URL.RequestURI()}}
		out = append(out, charsetLink{Label: labels[i], URL: "/settings/charset?" + q.Encode()})
	}
	return out
}

func (a *app) recordRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		a.mu.Lock()
		a.requestCount++
		if rw.status >= 400 {
			a.errorCount++
		}
		path := truncateText(r.URL.Path, 300)
		a.accessLog = append(a.accessLog, accessEntry{At: time.Now().Format("2006-01-02 15:04:05"), Method: r.Method, Path: path, Status: rw.status})
		if len(a.accessLog) > 100 {
			a.accessLog = append([]accessEntry(nil), a.accessLog[len(a.accessLog)-100:]...)
		}
		a.mu.Unlock()
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) { w.status = code; w.ResponseWriter.WriteHeader(code) }

func (a *app) stats() statsSnapshot {
	a.mu.RLock()
	defer a.mu.RUnlock()
	up := time.Since(a.startedAt)
	rate := 0.0
	if a.requestCount > 0 {
		rate = float64(a.errorCount) / float64(a.requestCount)
	}
	status, score := "Calm", 100
	if a.requestCount > 0 && rate >= .10 {
		status, score = "Rough", 15
	} else if a.requestCount > 0 && rate >= .03 {
		status, score = "Unsteady", 45
	} else if up.Seconds() > 0 && float64(a.requestCount)/up.Seconds() > 1 {
		status, score = "Busy", 75
	}
	f := (score + 9) / 10
	return statsSnapshot{Uptime: up.Round(time.Second).String(), Requests: a.requestCount, Relays: a.relayCount, Errors: a.errorCount, Status: status, Meter: strings.Repeat("#", f) + strings.Repeat("-", 10-f), ErrorRate: fmt.Sprintf("%.1f%%", rate*100), Recent: append([]accessEntry(nil), a.accessLog...)}
}

func (a *app) statsPage(w http.ResponseWriter, r *http.Request) {
	d := struct {
		Stats        statsSnapshot
		CharsetLabel string
		Notice       string
	}{Stats: a.stats(), CharsetLabel: charsetLabel(resolvedCharset(charsetChoice(r), r.UserAgent())), Notice: a.getNotice()}
	if err := writeHTML(w, r, statsHTML, d); err != nil {
		http.Error(w, "Could not render statistics", 500)
	}
}
func (a *app) selectCharset(w http.ResponseWriter, r *http.Request) {
	choice := validCharset(r.URL.Query().Get("charset"))
	if choice == "" {
		http.Error(w, "Invalid character set", 400)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: charsetCookie, Value: choice, Path: "/", MaxAge: 31536000, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	back := r.URL.Query().Get("return")
	if !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") {
		back = "/"
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
func (a *app) countRelay()    { a.mu.Lock(); a.relayCount++; a.mu.Unlock() }
func (a *app) recordFailure() { a.mu.Lock(); a.errorCount++; a.mu.Unlock() }
func (a *app) logf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "LANBridge: "+format+"\n", args...)
}

var statsHTML = template.Must(template.New("stats").Parse(`<!doctype html><html><head><meta charset="{{.CharsetLabel}}"><title>Bridge statistics</title></head><body>{{if .Notice}}<table width="100%" border="1"><tr><td><b>Notice:</b> {{.Notice}}</td></tr></table>{{end}}<h1>Bridge statistics</h1><p><a href="/">Portal</a> | <a href="/browser">Virtual browser</a> | <a href="/browser/cache">Cache</a> | <a href="/admin/notice">Notice settings</a></p><table border="1" cellpadding="4"><tr><th>Uptime</th><th>Requests</th><th>Relays</th><th>Errors</th><th>Error rate</th><th>Status</th><th>Meter</th></tr><tr><td>{{.Stats.Uptime}}</td><td>{{.Stats.Requests}}</td><td>{{.Stats.Relays}}</td><td>{{.Stats.Errors}}</td><td>{{.Stats.ErrorRate}}</td><td>{{.Stats.Status}}</td><td><tt>{{.Stats.Meter}}</tt></td></tr></table><h2>Recent access</h2><table border="1" cellpadding="4"><tr><th>Time</th><th>Method</th><th>Path</th><th>Status</th></tr>{{range .Stats.Recent}}<tr><td>{{.At}}</td><td>{{.Method}}</td><td>{{.Path}}</td><td>{{.Status}}</td></tr>{{else}}<tr><td colspan="4">No requests yet.</td></tr>{{end}}</table></body></html>`))
