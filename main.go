package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxUploadBytes = 1 << 30

type message struct {
	Name string
	Text string
	When string
}

type gameServer struct {
	ID      int
	Name    string
	Address string
	Status  string
}

type sharedFileView struct {
	Name, Ext, Hash string
	Size            int64
}
type fileListData struct {
	Files                             []sharedFileView
	Extensions                        []string
	SelectedExt, Notice, CharsetLabel string
}

type app struct {
	mode           string
	adminIP        string
	adminPassword  string
	share          string
	bookmarkPath   string
	cachePath      string
	noticePath     string
	timelinePath   string
	mu             sync.RWMutex
	messages       []message
	servers        []gameServer
	bookmarks      []bookmark
	nextBookmarkID int
	startedAt      time.Time
	requestCount   uint64
	relayCount     uint64
	accessLog      []accessEntry
	browserCache   []cacheEntry
	notice         string
	errorCount     uint64
	nextServerID   int
	timeline       []timelineEvent
}

type pageData struct {
	Title        string
	ModeLabel    string
	Admin        bool
	CanLogin     bool
	CSRF         string
	Events       []timelineEvent
	Legacy       bool
	Messages     []message
	Servers      []gameServer
	Bookmarks    []bookmarkView
	CharsetLabel string
	CharsetLinks []charsetLink
	Stats        statsSnapshot
	Notice       string
}

var page = template.Must(template.New("page").Parse(`<!doctype html>
<html><head><meta charset="{{.CharsetLabel}}"><title>{{.Title}}</title></head>
<body>
{{if .Notice}}<table width="100%" border="1" cellpadding="4"><tr><td><b>Notice:</b> {{.Notice}}</td></tr></table>{{end}}
<h1>LAN Party Bridge</h1>
<p>Mode: {{.ModeLabel}}</p>
<p><a href="/">Home</a> | <a href="/files/">Files</a> | <a href="/chat/">Board</a> | <a href="/servers/">Game servers</a> | <a href="/browser">Virtual browser</a> | <a href="/timeline">Timeline</a> | <a href="/browser/cache">Cache</a> | <a href="/stats/">Statistics</a> | {{if .Admin}}<a href="/admin/">Admin</a>{{else if .CanLogin}}<a href="/admin/login">Admin login</a>{{else}}Guest{{end}} | <a href="/plain">Plain text</a></p>
<p>Encoding: {{range .CharsetLinks}}<a href="{{.URL}}">{{.Label}}</a> {{end}}</p>
{{if eq .Title "LAN Party Bridge"}}
<h2>Welcome</h2><p>A lightweight portal for this LAN party.</p>
<h2>Game servers</h2>{{template "servers" .}}
<h2>Recent events</h2>{{template "timeline" .}}
<h2>Recent messages</h2>{{template "messages" .}}
<h2>Bookmarks and LAN links</h2>{{template "bookmarks" .}}
{{if .Admin}}<h2>Quick bookmark</h2><form method="post" action="/bookmarks/add"><input type="hidden" name="csrf" value="{{.CSRF}}"><p>Title: <input name="title" maxlength="160"> URL or local path: <input name="url" size="45"> <input type="submit" value="Add"></p></form>{{end}}
<h2>Bridge status</h2><table border="1" cellpadding="4"><tr><th>Uptime</th><th>Requests</th><th>Relays</th><th>Errors</th><th>Error rate</th><th>Status</th><th>Meter</th></tr><tr><td>{{.Stats.Uptime}}</td><td>{{.Stats.Requests}}</td><td>{{.Stats.Relays}}</td><td>{{.Stats.Errors}}</td><td>{{.Stats.ErrorRate}}</td><td>{{.Stats.Status}}</td><td><tt>{{.Stats.Meter}}</tt></td></tr></table>
<h3>Recent access</h3><table border="1" cellpadding="4"><tr><th>Time</th><th>Method</th><th>Path</th><th>Status</th></tr>{{range .Stats.Recent}}<tr><td>{{.At}}</td><td>{{.Method}}</td><td>{{.Path}}</td><td>{{.Status}}</td></tr>{{else}}<tr><td colspan="4">No requests yet.</td></tr>{{end}}</table>
{{else if eq .Title "Files"}}
<h2>Shared files</h2><p><a href="/files/list">Browse and download files</a></p>
{{if .Admin}}<form action="/files/upload" method="post" enctype="multipart/form-data"><input type="hidden" name="csrf" value="{{.CSRF}}"><p><input type="file" name="file"> <input type="submit" value="Upload"></p></form>{{else}}<p>File changes are managed by the party administrator.</p>{{end}}
{{else if eq .Title "Local board"}}
<h2>Post a message</h2><form action="/chat/post" method="post"><p>Name: <input name="name" maxlength="40"></p><p>Message: <input name="text" maxlength="1000" size="60"></p><p><input type="submit" value="Post"></p></form>
<h2>Messages</h2>{{template "messages" .}}
{{else if eq .Title "Game servers"}}
<h2>Add a server</h2><form action="/servers/add" method="post"><p>Name: <input name="name" maxlength="80"></p><p>Address (host:port): <input name="address" maxlength="120"></p><p><input type="submit" value="Add"></p></form>
{{template "servers" .}}
{{end}}
</body></html>`))

var fileListHTML = template.Must(template.New("file-list").Parse(`<!doctype html><html><head><meta charset="{{.CharsetLabel}}"><title>Shared files</title></head><body>{{if .Notice}}<table width="100%" border="1" cellpadding="4"><tr><td><b>Notice:</b> {{.Notice}}</td></tr></table>{{end}}<h1>Shared files</h1><p><a href="/">Portal</a> | <a href="/files/">Files</a></p><form method="get" action="/files/list"><p>Extension: <select name="ext"><option value="">All</option>{{range .Extensions}}<option value="{{.}}" {{if eq . $.SelectedExt}}selected{{end}}>{{.}}</option>{{end}}</select> <input type="submit" value="Filter"></p></form><form method="post" action="/files/zip"><table border="1" cellpadding="4"><tr><th>Select</th><th>File</th><th>Extension</th><th>Bytes</th><th>SHA-256</th></tr>{{range .Files}}<tr><td><input type="checkbox" name="files" value="{{.Name}}"></td><td><a href="/files/download/{{.Name}}">{{.Name}}</a></td><td>{{.Ext}}</td><td>{{.Size}}</td><td><tt>{{.Hash}}</tt></td></tr>{{else}}<tr><td colspan="5">No files match this filter.</td></tr>{{end}}</table><p><input type="submit" value="Download selected files as ZIP"></p></form></body></html>`))

func init() {
	_, _ = page.New("messages").Parse(`<table border="1" cellpadding="4"><tr><th>Time</th><th>Name</th><th>Message</th></tr>{{range .Messages}}<tr><td>{{.When}}</td><td>{{.Name}}</td><td>{{.Text}}</td></tr>{{else}}<tr><td colspan="3">No messages yet.</td></tr>{{end}}</table>`)
	_, _ = page.New("servers").Parse(`<table border="1" cellpadding="4"><tr><th>Name</th><th>Address</th><th>Status</th></tr>{{range .Servers}}<tr><td>{{.Name}}</td><td>{{.Address}}</td><td>{{.Status}}</td></tr>{{else}}<tr><td colspan="3">No servers registered.</td></tr>{{end}}</table>`)
	_, _ = page.New("timeline").Parse(`<table border="1" cellpadding="4"><tr><th>Time</th><th>Event</th><th>Details</th></tr>{{range .Events}}<tr><td>{{.At.Format "2006-01-02 15:04:05"}}</td><td>{{.Kind}}</td><td>{{.Text}}</td></tr>{{else}}<tr><td colspan="3">No events yet.</td></tr>{{end}}</table><p><a href="/timeline">Full timeline</a></p>`)
	_, _ = page.New("bookmarks").Parse(`<table border="1" cellpadding="4"><tr><th>Link</th>{{if .Admin}}<th>Action</th>{{end}}</tr>{{range .Bookmarks}}<tr><td><a href="{{.Href}}">{{.Title}}</a></td>{{if $.Admin}}<td><form method="post" action="/bookmarks/delete"><input type="hidden" name="csrf" value="{{$.CSRF}}"><input type="hidden" name="id" value="{{.ID}}"><input type="submit" value="Delete"></form></td>{{end}}</tr>{{else}}<tr><td colspan="2">No bookmarks yet.</td></tr>{{end}}</table>`)
}

func main() {
	mode := strings.ToLower(envOr("LANBRIDGE_MODE", "personal"))
	if mode != "personal" && mode != "party" {
		log.Fatal("LANBRIDGE_MODE must be 'personal' or 'party'")
	}
	defaultAddr := ":8080"
	addr := envOr("LANBRIDGE_ADDR", defaultAddr)
	share := envOr("LANBRIDGE_SHARE", "./shared")
	if err := os.MkdirAll(share, 0755); err != nil {
		log.Fatal(err)
	}
	absShare, err := filepath.Abs(share)
	if err != nil {
		log.Fatal(err)
	}
	bookmarkPath := envOr("LANBRIDGE_BOOKMARKS", "./bookmarks.json")
	cachePath := envOr("LANBRIDGE_CACHE", "./browser-cache.json")
	noticePath := envOr("LANBRIDGE_NOTICE", "./notice.json")
	timelinePath := envOr("LANBRIDGE_TIMELINE", "./timeline.json")
	adminIP := strings.TrimSpace(os.Getenv("LANBRIDGE_ADMIN_IP"))
	adminPassword := os.Getenv("LANBRIDGE_ADMIN_PASSWORD")
	if mode == "party" && (adminIP == "" || adminPassword == "") {
		log.Printf("WARNING: party admin actions are disabled until LANBRIDGE_ADMIN_IP and LANBRIDGE_ADMIN_PASSWORD are configured")
	}
	a := &app{mode: mode, adminIP: adminIP, adminPassword: adminPassword, share: absShare, bookmarkPath: bookmarkPath, cachePath: cachePath, noticePath: noticePath, timelinePath: timelinePath, startedAt: time.Now()}
	a.loadBookmarks()
	a.loadCache()
	a.loadNotice()
	a.loadTimeline()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", a.home)
	mux.HandleFunc("GET /files/", a.filesPage)
	mux.HandleFunc("GET /files/list", a.fileList)
	mux.HandleFunc("POST /files/zip", a.downloadZip)
	mux.HandleFunc("GET /files/download/", a.download)
	mux.HandleFunc("POST /files/upload", a.upload)
	mux.HandleFunc("GET /chat/", a.chatPage)
	mux.HandleFunc("POST /chat/post", a.postMessage)
	mux.HandleFunc("GET /servers/", a.serversPage)
	mux.HandleFunc("POST /servers/add", a.addServer)
	mux.HandleFunc("GET /browser", a.virtualBrowser)
	mux.HandleFunc("GET /browser/image", a.virtualBrowserImage)
	mux.HandleFunc("GET /browser/cache", a.cacheList)
	mux.HandleFunc("POST /browser/cache/clear", a.clearCache)
	mux.HandleFunc("POST /browser/offline", a.setOffline)
	mux.HandleFunc("GET /admin/notice", a.noticePage)
	mux.HandleFunc("POST /admin/notice", a.setNotice)
	mux.HandleFunc("GET /admin/", a.adminHome)
	mux.HandleFunc("GET /admin/login", a.adminLoginPage)
	mux.HandleFunc("POST /admin/login", a.adminLogin)
	mux.HandleFunc("POST /admin/logout", a.adminLogout)
	mux.HandleFunc("POST /admin/files/delete", a.deleteSharedFiles)
	mux.HandleFunc("GET /settings/charset", a.selectCharset)
	mux.HandleFunc("POST /bookmarks/add", a.addBookmark)
	mux.HandleFunc("POST /bookmarks/delete", a.deleteBookmark)
	mux.HandleFunc("GET /stats/", a.statsPage)
	mux.HandleFunc("GET /plain", a.plainSummary)
	mux.HandleFunc("GET /plain/servers", a.plainServers)
	mux.HandleFunc("GET /plain/files", a.plainFiles)
	mux.HandleFunc("GET /plain/board", a.plainBoard)
	mux.HandleFunc("GET /plain/status", a.plainStatus)
	mux.HandleFunc("GET /plain/timeline", a.plainTimeline)
	mux.HandleFunc("GET /timeline", a.timelinePage)
	log.Printf("LAN Party Bridge mode=%s listening on %s; sharing %s", mode, addr, absShare)
	go a.monitorServers()
	log.Fatal(http.ListenAndServe(addr, a.recordRequest(mux)))
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func (a *app) render(w http.ResponseWriter, r *http.Request, d pageData) {
	d.Admin = a.isAdmin(r)
	d.CanLogin = a.mode == "party" && a.adminPassword != "" && a.adminIPAllowed(r)
	d.CSRF = a.adminCSRF(r)
	if a.mode == "party" {
		d.ModeLabel = "LAN party (shared)"
	} else {
		d.ModeLabel = "Personal (this PC only)"
	}
	d.Legacy = isLegacy(r.UserAgent())
	d.CharsetLabel = charsetLabel(resolvedCharset(charsetChoice(r), r.UserAgent()))
	d.CharsetLinks = makeCharsetLinks(r)
	d.Notice = a.getNotice()
	a.mu.RLock()
	d.Bookmarks = presentBookmarks(a.bookmarks)
	a.mu.RUnlock()
	if d.Title == "LAN Party Bridge" {
		d.Stats = a.stats()
		d.Events = a.recentTimeline(10)
		if len(d.Stats.Recent) > 5 {
			d.Stats.Recent = d.Stats.Recent[len(d.Stats.Recent)-5:]
		}
	}
	if err := writeHTML(w, r, page, d); err != nil {
		log.Printf("render: %v", err)
	}
}

func isLegacy(ua string) bool {
	u := strings.ToLower(ua)
	return strings.Contains(u, "msie 5") || strings.Contains(u, "msie 6") || strings.Contains(u, "netscape") || strings.Contains(u, "mozilla/4.")
}

func (a *app) home(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	a.mu.RLock()
	d := pageData{Title: "LAN Party Bridge", Messages: recentMessages(a.messages, 10), Servers: append([]gameServer(nil), a.servers...)}
	a.mu.RUnlock()
	a.render(w, r, d)
}
func (a *app) filesPage(w http.ResponseWriter, r *http.Request) {
	a.render(w, r, pageData{Title: "Files"})
}
func (a *app) chatPage(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	msgs := recentMessages(a.messages, 100)
	a.mu.RUnlock()
	a.render(w, r, pageData{Title: "Local board", Messages: msgs})
}
func (a *app) serversPage(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	servers := append([]gameServer(nil), a.servers...)
	a.mu.RUnlock()
	a.render(w, r, pageData{Title: "Game servers", Servers: servers})
}

func (a *app) fileList(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(a.share)
	if err != nil {
		http.Error(w, "Could not read shared directory", 500)
		return
	}
	selected := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("ext")))
	if selected != "" && !strings.HasPrefix(selected, ".") {
		selected = "." + selected
	}
	d := fileListData{SelectedExt: selected, Notice: a.getNotice(), CharsetLabel: charsetLabel(resolvedCharset(charsetChoice(r), r.UserAgent()))}
	extSet := map[string]bool{}
	for _, e := range entries {
		info, infoErr := e.Info()
		if infoErr != nil || !info.Mode().IsRegular() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext != "" {
			extSet[ext] = true
		}
		if selected != "" && ext != selected {
			continue
		}
		f, openErr := os.Open(filepath.Join(a.share, e.Name()))
		if openErr != nil {
			continue
		}
		h := sha256.New()
		_, hashErr := io.Copy(h, f)
		closeErr := f.Close()
		if hashErr != nil || closeErr != nil {
			continue
		}
		d.Files = append(d.Files, sharedFileView{Name: e.Name(), Ext: ext, Hash: hex.EncodeToString(h.Sum(nil)), Size: info.Size()})
	}
	for ext := range extSet {
		d.Extensions = append(d.Extensions, ext)
	}
	sort.Strings(d.Extensions)
	if err := writeHTML(w, r, fileListHTML, d); err != nil {
		http.Error(w, "Could not render file list", 500)
	}
}

func (a *app) downloadZip(w http.ResponseWriter, r *http.Request) {
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid selection", 400)
		return
	}
	names := r.Form["files"]
	if len(names) == 0 || len(names) > 500 {
		http.Error(w, "Select between 1 and 500 files", 400)
		return
	}
	tmp, err := os.CreateTemp("", "lanbridge-*.zip")
	if err != nil {
		http.Error(w, "Could not create archive", 500)
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	zw := zip.NewWriter(tmp)
	for _, name := range names {
		if name == "" || filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
			_ = zw.Close()
			_ = tmp.Close()
			http.Error(w, "Invalid filename", 400)
			return
		}
		path := filepath.Join(a.share, name)
		info, statErr := os.Lstat(path)
		if statErr != nil || !info.Mode().IsRegular() {
			_ = zw.Close()
			_ = tmp.Close()
			http.Error(w, "Selected file is unavailable", 400)
			return
		}
		in, openErr := os.Open(path)
		if openErr != nil {
			_ = zw.Close()
			_ = tmp.Close()
			http.Error(w, "Could not read selected file", 500)
			return
		}
		out, copyErr := zw.Create(filepath.Base(name))
		if copyErr == nil {
			_, copyErr = io.Copy(out, in)
		}
		closeErr := in.Close()
		if copyErr != nil || closeErr != nil {
			_ = zw.Close()
			_ = tmp.Close()
			http.Error(w, "Could not create archive", 500)
			return
		}
	}
	if err = zw.Close(); err == nil {
		_, err = tmp.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = tmp.Close()
		http.Error(w, "Could not finish archive", 500)
		return
	}
	defer tmp.Close()
	info, err := tmp.Stat()
	if err != nil {
		http.Error(w, "Could not read archive", 500)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="lanbridge-files.zip"`)
	http.ServeContent(w, r, "lanbridge-files.zip", time.Now(), io.NewSectionReader(tmp, 0, info.Size()))
}

func (a *app) download(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/files/download/")
	if name == "" || filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(a.share, name)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, path)
}

func (a *app) upload(w http.ResponseWriter, r *http.Request) {
	if !a.requireAdmin(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		http.Error(w, "Upload too large or invalid", http.StatusRequestEntityTooLarge)
		return
	}
	if !a.requireAdminPost(w, r) {
		return
	}
	f, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "Choose a file", 400)
		return
	}
	defer f.Close()
	name := filepath.Base(decodeInput(header.Filename, resolvedCharset(charsetChoice(r), r.UserAgent())))
	if name == "." || name == "" || strings.ContainsAny(name, `/\\`) {
		http.Error(w, "Invalid filename", 400)
		return
	}
	dst, err := os.OpenFile(filepath.Join(a.share, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		http.Error(w, "File could not be created (it may already exist)", 409)
		return
	}
	_, copyErr := io.Copy(dst, f)
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(filepath.Join(a.share, name))
		http.Error(w, "Upload failed", 500)
		return
	}
	a.recordEvent("FILE", "Added: "+name)
	http.Redirect(w, r, "/files/list", http.StatusSeeOther)
}

func (a *app) postMessage(w http.ResponseWriter, r *http.Request) {
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	name, text := strings.TrimSpace(r.FormValue("name")), strings.TrimSpace(r.FormValue("text"))
	if name == "" {
		name = "Guest"
	}
	if len(name) > 120 {
		name = truncateText(name, 120)
	}
	if len(text) == 0 || len(text) > 3000 {
		http.Error(w, "Message must be 1 to 3000 bytes", 400)
		return
	}
	a.mu.Lock()
	a.messages = append(a.messages, message{Name: name, Text: text, When: time.Now().Format("15:04:05")})
	if len(a.messages) > 500 {
		a.messages = append([]message(nil), a.messages[len(a.messages)-500:]...)
	}
	a.mu.Unlock()
	a.recordEvent("BOARD", name+": "+truncateText(text, 180))
	http.Redirect(w, r, "/chat/", http.StatusSeeOther)
}

func (a *app) addServer(w http.ResponseWriter, r *http.Request) {
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	n, addr := strings.TrimSpace(r.FormValue("name")), strings.TrimSpace(r.FormValue("address"))
	if n == "" || addr == "" || len(n) > 160 || len(addr) > 240 {
		http.Error(w, "Enter a name and host:port address", 400)
		return
	}
	a.mu.Lock()
	if len(a.servers) >= maxGameServers {
		a.mu.Unlock()
		http.Error(w, "Server list is full", 400)
		return
	}
	if !validServerAddress(addr) {
		a.mu.Unlock()
		http.Error(w, "Use a valid host:port address", 400)
		return
	}
	a.nextServerID++
	a.servers = append(a.servers, gameServer{ID: a.nextServerID, Name: n, Address: addr, Status: "UNKNOWN"})
	a.mu.Unlock()
	a.recordEvent("SERVER", "Registered: "+n+" ("+addr+")")
	http.Redirect(w, r, "/servers/", http.StatusSeeOther)
}

func recentMessages(in []message, limit int) []message {
	if len(in) > limit {
		in = in[len(in)-limit:]
	}
	out := make([]message, len(in))
	copy(out, in)
	return out
}
