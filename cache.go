package main

import (
	"encoding/json"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxBrowserCacheEntries = 20
const offlineCookie = "lanbridge_offline"

type cacheEntry struct {
	URL       string        `json:"url"`
	Mode      string        `json:"mode"`
	FetchedAt time.Time     `json:"fetched_at"`
	Title     string        `json:"title"`
	Text      string        `json:"text"`
	Links     []browserLink `json:"links,omitempty"`
}

func (a *app) loadCache() {
	if info, err := os.Stat(a.cachePath); err == nil && info.Size() > 16<<20 {
		a.logf("browser cache exceeds the 16 MiB load limit; ignoring it")
		return
	}
	b, err := os.ReadFile(a.cachePath)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		a.logf("browser cache load failed: %v", err)
		return
	}
	var entries []cacheEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		a.logf("browser cache file invalid: %v", err)
		return
	}
	if len(entries) > maxBrowserCacheEntries {
		entries = entries[len(entries)-maxBrowserCacheEntries:]
	}
	a.browserCache = entries
}

func (a *app) loadNotice() {
	b, err := os.ReadFile(a.noticePath)
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		a.logf("notice load failed: %v", err)
		return
	}
	var text string
	if err = json.Unmarshal(b, &text); err != nil {
		a.logf("notice file invalid: %v", err)
		return
	}
	a.notice = truncateText(text, 180)
}

func (a *app) saveNoticeLocked() error {
	b, err := json.Marshal(a.notice)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(a.noticePath), 0755); err != nil {
		return err
	}
	tmp := a.noticePath + ".tmp"
	if err = os.WriteFile(tmp, b, 0644); err != nil {
		return err
	}
	if err = os.Rename(tmp, a.noticePath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (a *app) saveCacheLocked() error {
	b, err := json.MarshalIndent(a.browserCache, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(a.cachePath), 0755); err != nil {
		return err
	}
	tmp := a.cachePath + ".tmp"
	if err = os.WriteFile(tmp, b, 0644); err != nil {
		return err
	}
	if err = os.Rename(tmp, a.cachePath); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func (a *app) cachePage(entry cacheEntry) {
	if entry.Mode == "raw" {
		entry.Text = truncateText(entry.Text, 200000)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	key := cacheKey(entry.URL, entry.Mode)
	filtered := a.browserCache[:0]
	for _, old := range a.browserCache {
		if cacheKey(old.URL, old.Mode) != key {
			filtered = append(filtered, old)
		}
	}
	a.browserCache = append(filtered, entry)
	if len(a.browserCache) > maxBrowserCacheEntries {
		a.browserCache = append([]cacheEntry(nil), a.browserCache[len(a.browserCache)-maxBrowserCacheEntries:]...)
	}
	if err := a.saveCacheLocked(); err != nil {
		a.logf("browser cache save failed: %v", err)
	}
}

func cacheKey(target, mode string) string { return mode + "\n" + target }
func (a *app) cachedPage(target, mode string) (cacheEntry, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	for i := len(a.browserCache) - 1; i >= 0; i-- {
		if a.browserCache[i].URL == target && a.browserCache[i].Mode == mode {
			return a.browserCache[i], true
		}
	}
	return cacheEntry{}, false
}
func (a *app) offlineMode(r *http.Request) bool {
	if r.URL.Query().Has("offline") {
		return r.URL.Query().Get("offline") == "1"
	}
	c, err := r.Cookie(offlineCookie)
	return err == nil && c.Value == "1"
}
func (a *app) setOffline(w http.ResponseWriter, r *http.Request) {
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	value := "0"
	if r.FormValue("offline") == "1" {
		value = "1"
	}
	http.SetCookie(w, &http.Cookie{Name: offlineCookie, Value: value, Path: "/", MaxAge: 31536000, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	back := r.FormValue("return")
	parsed, parseErr := url.Parse(back)
	if parseErr != nil || !strings.HasPrefix(back, "/") || strings.HasPrefix(back, "//") || parsed.IsAbs() || parsed.Host != "" {
		parsed, _ = url.Parse("/browser")
	}
	q := parsed.Query()
	q.Del("offline")
	if value == "1" {
		q.Set("offline", "1")
	}
	parsed.RawQuery = q.Encode()
	back = parsed.RequestURI()
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (a *app) cacheList(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	entries := append([]cacheEntry(nil), a.browserCache...)
	a.mu.RUnlock()
	data := struct {
		Entries      []cacheEntry
		Notice       string
		CharsetLabel string
		CharsetLinks []charsetLink
		Admin        bool
		CSRF         string
	}{Entries: entries, Notice: a.getNotice(), CharsetLabel: charsetLabel(resolvedCharset(charsetChoice(r), r.UserAgent())), CharsetLinks: makeCharsetLinks(r), Admin: a.isAdmin(r), CSRF: a.adminCSRF(r)}
	if err := writeHTML(w, r, cacheListHTML, data); err != nil {
		http.Error(w, "Could not render cache", 500)
	}
}

func (a *app) clearCache(w http.ResponseWriter, r *http.Request) {
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	if !a.requireAdminPost(w, r) {
		return
	}
	a.mu.Lock()
	old := a.browserCache
	a.browserCache = nil
	err := a.saveCacheLocked()
	if err != nil {
		a.browserCache = old
	}
	a.mu.Unlock()
	if err != nil {
		http.Error(w, "Could not clear cache", 500)
		return
	}
	if len(old) > 0 {
		a.recordEvent("CACHE", "Browser cache cleared")
	}
	http.Redirect(w, r, "/browser/cache", http.StatusSeeOther)
}

func (a *app) setNotice(w http.ResponseWriter, r *http.Request) {
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	if !a.requireAdminPost(w, r) {
		return
	}
	text := strings.TrimSpace(r.FormValue("notice"))
	if r.FormValue("clear") == "1" {
		text = ""
	}
	if len([]rune(text)) > 180 {
		http.Error(w, "Notice must be 180 characters or fewer", 400)
		return
	}
	a.mu.Lock()
	old := a.notice
	a.notice = text
	err := a.saveNoticeLocked()
	if err != nil {
		a.notice = old
	}
	a.mu.Unlock()
	if err != nil {
		http.Error(w, "Could not save notice", 500)
		return
	}
	if old != text {
		label := "Notice updated"
		if text == "" {
			label = "Notice cleared"
		}
		a.recordEvent("NOTICE", label)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) noticePage(w http.ResponseWriter, r *http.Request) {
	if !a.requireAdmin(w, r) {
		return
	}
	d := struct {
		Notice, CharsetLabel string
		CharsetLinks         []charsetLink
		CSRF                 string
	}{Notice: a.getNotice(), CharsetLabel: charsetLabel(resolvedCharset(charsetChoice(r), r.UserAgent())), CharsetLinks: makeCharsetLinks(r), CSRF: a.adminCSRF(r)}
	if err := writeHTML(w, r, noticeHTML, d); err != nil {
		http.Error(w, "Could not render notice settings", 500)
	}
}

func (a *app) getNotice() string { a.mu.RLock(); defer a.mu.RUnlock(); return a.notice }

var cacheListHTML = template.Must(template.New("cache-list").Parse(`<!doctype html><html><head><meta charset="{{.CharsetLabel}}"><title>Browser cache</title></head><body>{{if .Notice}}<table width="100%" border="1"><tr><td><b>Notice:</b> {{.Notice}}</td></tr></table>{{end}}<h1>Virtual browser cache</h1><p><a href="/">Portal</a> | <a href="/browser">Virtual browser</a></p><p>Encoding: {{range .CharsetLinks}}<a href="{{.URL}}">{{.Label}}</a> {{end}}</p>{{if .Admin}}<form method="post" action="/browser/cache/clear"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="submit" value="Clear all cached pages"></form>{{end}}<table border="1" cellpadding="4"><tr><th>Fetched</th><th>Mode</th><th>Page</th><th>Open offline</th></tr>{{range .Entries}}<tr><td>{{.FetchedAt.Format "2006-01-02 15:04:05"}}</td><td>{{.Mode}}</td><td>{{.Title}}</td><td><a href="/browser?url={{urlquery .URL}}&amp;mode={{.Mode}}&amp;offline=1">Open</a></td></tr>{{else}}<tr><td colspan="4">No pages cached.</td></tr>{{end}}</table></body></html>`))

var noticeHTML = template.Must(template.New("notice-settings").Parse(`<!doctype html><html><head><meta charset="{{.CharsetLabel}}"><title>Notice settings</title></head><body>{{if .Notice}}<table width="100%" border="1"><tr><td><b>Current notice:</b> {{.Notice}}</td></tr></table>{{end}}<h1>Notice settings</h1><p><a href="/">Portal</a></p><p>Encoding: {{range .CharsetLinks}}<a href="{{.URL}}">{{.Label}}</a> {{end}}</p><form method="post" action="/admin/notice"><input type="hidden" name="csrf" value="{{.CSRF}}"><p>Message (180 characters maximum): <input name="notice" size="70" maxlength="180" value="{{.Notice}}"> <input type="submit" value="Save notice"></p></form><form method="post" action="/admin/notice"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="hidden" name="notice" value=""><input type="hidden" name="clear" value="1"><input type="submit" value="Clear notice"></form></body></html>`))
