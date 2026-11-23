package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"html/template"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const adminCookie = "lanbridge_admin"
const adminSessionLifetime = 12 * time.Hour

type adminData struct {
	Files                      []string
	Notice, CharsetLabel, CSRF string
	AdminIP                    string
}

func (a *app) adminIPAllowed(r *http.Request) bool {
	allowed := net.ParseIP(strings.TrimSpace(a.adminIP))
	if allowed == nil {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	remote := net.ParseIP(strings.Trim(host, "[]"))
	return remote != nil && remote.Equal(allowed)
}

func (a *app) isAdmin(r *http.Request) bool {
	if a.mode != "party" {
		return true
	}
	if a.adminPassword == "" || !a.adminIPAllowed(r) {
		return false
	}
	c, err := r.Cookie(adminCookie)
	if err != nil {
		return false
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 2 {
		return false
	}
	expires, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || time.Now().Unix() > expires {
		return false
	}
	got, err := hex.DecodeString(parts[1])
	if err != nil {
		return false
	}
	return hmac.Equal(got, a.adminSignature(parts[0]))
}

func (a *app) adminSignature(expires string) []byte {
	mac := hmac.New(sha256.New, []byte(a.adminPassword))
	_, _ = mac.Write([]byte("lanbridge-admin\n" + expires + "\n" + a.adminIP))
	return mac.Sum(nil)
}

func (a *app) adminCSRF(r *http.Request) string {
	c, err := r.Cookie(adminCookie)
	if err != nil {
		return ""
	}
	parts := strings.Split(c.Value, ".")
	if len(parts) != 2 {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(a.adminPassword))
	_, _ = mac.Write([]byte("lanbridge-csrf\n" + parts[0] + "\n" + a.adminIP))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *app) requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	if a.isAdmin(r) {
		return true
	}
	if a.mode == "party" && (a.adminIP == "" || a.adminPassword == "") {
		http.Error(w, "Party admin is disabled. Configure LANBRIDGE_ADMIN_IP and LANBRIDGE_ADMIN_PASSWORD.", http.StatusForbidden)
	} else if a.mode == "party" && !a.adminIPAllowed(r) {
		http.Error(w, "Administrator controls are available only from the configured admin PC.", http.StatusForbidden)
	} else {
		http.Error(w, "Administrator login required.", http.StatusForbidden)
	}
	return false
}

func (a *app) requireAdminPost(w http.ResponseWriter, r *http.Request) bool {
	if !a.requireAdmin(w, r) {
		return false
	}
	if a.mode != "party" {
		return true
	}
	expected, got := a.adminCSRF(r), r.FormValue("csrf")
	if expected == "" || subtle.ConstantTimeCompare([]byte(expected), []byte(got)) != 1 {
		http.Error(w, "Invalid admin form token. Reload the page and try again.", http.StatusForbidden)
		return false
	}
	return true
}

func (a *app) adminLoginPage(w http.ResponseWriter, r *http.Request) {
	if a.mode != "party" {
		http.Redirect(w, r, "/admin/", http.StatusSeeOther)
		return
	}
	if !a.adminIPAllowed(r) {
		http.Error(w, "Administrator login is available only from the configured admin PC.", http.StatusForbidden)
		return
	}
	d := struct{ Error, CharsetLabel string }{Error: r.URL.Query().Get("error"), CharsetLabel: charsetLabel(resolvedCharset(charsetChoice(r), r.UserAgent()))}
	if a.adminPassword == "" || a.adminIP == "" {
		d.Error = "Set LANBRIDGE_ADMIN_IP and LANBRIDGE_ADMIN_PASSWORD before using party admin."
	}
	if err := writeHTML(w, r, adminLoginHTML, d); err != nil {
		http.Error(w, "Could not render login", 500)
	}
}

func (a *app) adminLogin(w http.ResponseWriter, r *http.Request) {
	if a.mode != "party" || !a.adminIPAllowed(r) {
		http.Error(w, "Administrator login is available only from the configured admin PC.", http.StatusForbidden)
		return
	}
	if a.adminIP == "" || a.adminPassword == "" {
		http.Error(w, "Party admin is not configured.", http.StatusForbidden)
		return
	}
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	password := r.FormValue("password")
	if subtle.ConstantTimeCompare([]byte(password), []byte(a.adminPassword)) != 1 {
		http.Redirect(w, r, "/admin/login?error=1", http.StatusSeeOther)
		return
	}
	expires := strconv.FormatInt(time.Now().Add(adminSessionLifetime).Unix(), 10)
	value := expires + "." + hex.EncodeToString(a.adminSignature(expires))
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: value, Path: "/", Expires: time.Now().Add(adminSessionLifetime), MaxAge: int(adminSessionLifetime.Seconds()), HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
	http.Redirect(w, r, "/admin/", http.StatusSeeOther)
}

func (a *app) adminLogout(w http.ResponseWriter, r *http.Request) {
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	if !a.requireAdminPost(w, r) {
		return
	}
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) adminHome(w http.ResponseWriter, r *http.Request) {
	if !a.requireAdmin(w, r) {
		return
	}
	entries, err := os.ReadDir(a.share)
	if err != nil {
		http.Error(w, "Could not read shared directory", 500)
		return
	}
	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() {
			files = append(files, entry.Name())
		}
	}
	d := adminData{Files: files, Notice: a.getNotice(), AdminIP: a.adminIP, CSRF: a.adminCSRF(r), CharsetLabel: charsetLabel(resolvedCharset(charsetChoice(r), r.UserAgent()))}
	if err := writeHTML(w, r, adminHTML, d); err != nil {
		http.Error(w, "Could not render admin page", 500)
	}
}

func (a *app) deleteSharedFiles(w http.ResponseWriter, r *http.Request) {
	if err := a.parseFormUTF8(r); err != nil {
		http.Error(w, "Invalid selection", 400)
		return
	}
	if !a.requireAdminPost(w, r) {
		return
	}
	names := r.Form["files"]
	if len(names) == 0 || len(names) > 500 {
		http.Error(w, "Select between 1 and 500 files", 400)
		return
	}
	removed := 0
	removedNames := make([]string, 0, len(names))
	for _, name := range names {
		if name == "" || filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) {
			continue
		}
		path := filepath.Join(a.share, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if os.Remove(path) == nil {
			removed++
			removedNames = append(removedNames, name)
		}
	}
	if removed > 0 {
		a.recordEvent("FILE", "Deleted: "+strings.Join(removedNames, ", "))
	}
	http.Redirect(w, r, "/admin/?deleted="+strconv.Itoa(removed), http.StatusSeeOther)
}

var adminLoginHTML = template.Must(template.New("admin-login").Parse(`<!doctype html><html><head><meta charset="{{.CharsetLabel}}"><title>Party admin login</title></head><body><h1>Party admin login</h1><p><a href="/">Back to portal</a></p>{{if .Error}}<p>Login failed or admin configuration is incomplete.</p>{{end}}<form method="post" action="/admin/login"><p>Password: <input type="password" name="password" maxlength="256"></p><p><input type="submit" value="Log in"></p></form></body></html>`))

var adminHTML = template.Must(template.New("admin").Parse(`<!doctype html><html><head><meta charset="{{.CharsetLabel}}"><title>LAN Party Admin</title></head><body>{{if .Notice}}<table width="100%" border="1"><tr><td><b>Notice:</b> {{.Notice}}</td></tr></table>{{end}}<h1>LAN Party Admin</h1><p><a href="/">Portal</a> | <a href="/admin/notice">Notice settings</a> | <a href="/browser/cache">Browser cache</a></p>{{if .AdminIP}}<p>Admin PC: {{.AdminIP}}</p>{{end}}<form method="post" action="/admin/logout"><input type="hidden" name="csrf" value="{{.CSRF}}"><input type="submit" value="Log out"></form><h2>Delete shared files</h2><form method="post" action="/admin/files/delete"><input type="hidden" name="csrf" value="{{.CSRF}}"><table border="1" cellpadding="4"><tr><th>Select</th><th>File</th></tr>{{range .Files}}<tr><td><input type="checkbox" name="files" value="{{.}}"></td><td>{{.}}</td></tr>{{else}}<tr><td colspan="2">No shared files.</td></tr>{{end}}</table><p><input type="submit" value="Delete selected files"></p></form></body></html>`))
