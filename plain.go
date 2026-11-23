package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"golang.org/x/text/encoding"
	"golang.org/x/text/transform"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

func (a *app) plainSummary(w http.ResponseWriter, r *http.Request) {
	a.mu.RLock()
	serverCount, messageCount := len(a.servers), len(a.messages)
	bookmarkCount := len(a.bookmarks)
	a.mu.RUnlock()
	entries, err := os.ReadDir(a.share)
	if err != nil {
		writePlainError(w, r, 500, "Could not read shared directory")
		return
	}
	files := 0
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			files++
		}
	}
	stats := a.stats()
	var b strings.Builder
	fmt.Fprintf(&b, "LAN Party Bridge - Summary\n=========================\n")
	modeLabel := "Personal (this PC only)"
	if a.mode == "party" {
		modeLabel = "LAN party (shared)"
	}
	fmt.Fprintf(&b, "Mode: %s\n", modeLabel)
	fmt.Fprintf(&b, "Portal: http://%s/\n", plainLine(r.Host))
	fmt.Fprintf(&b, "Servers: %d  (/plain/servers)\nFiles: %d  (/plain/files)\nBoard messages: %d  (/plain/board)\nBookmarks: %d\nTimeline: /plain/timeline\n", serverCount, files, messageCount, bookmarkCount)
	fmt.Fprintf(&b, "Status: %s [%s]  Error rate: %s\nUptime: %s  Requests: %d  Relays: %d\n", stats.Status, stats.Meter, stats.ErrorRate, stats.Uptime, stats.Requests, stats.Relays)
	if notice := a.getNotice(); notice != "" {
		fmt.Fprintf(&b, "Notice: %s\n", plainLine(notice))
	}
	b.WriteString("\nList endpoints accept ?limit=N (servers/files/board: up to 500; status: up to 100).\n")
	writePlain(w, r, b.String())
}

func (a *app) plainServers(w http.ResponseWriter, r *http.Request) {
	limit, ok := plainLimit(w, r, 50, 500)
	if !ok {
		return
	}
	a.mu.RLock()
	items := append([]gameServer(nil), a.servers...)
	a.mu.RUnlock()
	var b strings.Builder
	fmt.Fprintf(&b, "Game servers (%d)\n=================\n", len(items))
	for i, item := range items {
		if i >= limit {
			break
		}
		fmt.Fprintf(&b, "%d. %s - %s [%s]\n", i+1, plainLine(item.Name), plainLine(item.Address), plainLine(item.Status))
	}
	if len(items) == 0 {
		b.WriteString("No servers registered.\n")
	} else if len(items) > limit {
		fmt.Fprintf(&b, "... %d more; increase ?limit= up to 500 to show more.\n", len(items)-limit)
	}
	writePlain(w, r, b.String())
}

func (a *app) plainTimeline(w http.ResponseWriter, r *http.Request) {
	limit, ok := plainLimit(w, r, 30, maxTimelineEvents)
	if !ok {
		return
	}
	items := a.recentTimeline(limit)
	var b strings.Builder
	fmt.Fprintf(&b, "LAN timeline (%d shown; %d retained max)\n========================================\n", len(items), maxTimelineEvents)
	for _, item := range items {
		fmt.Fprintf(&b, "[%s] %s: %s\n", item.At.Format("2006-01-02 15:04:05"), plainLine(item.Kind), plainLine(item.Text))
	}
	if len(items) == 0 {
		b.WriteString("No events yet.\n")
	}
	writePlain(w, r, b.String())
}

func (a *app) plainFiles(w http.ResponseWriter, r *http.Request) {
	limit, ok := plainLimit(w, r, 100, 500)
	if !ok {
		return
	}
	entries, err := os.ReadDir(a.share)
	if err != nil {
		writePlainError(w, r, 500, "Could not read shared directory")
		return
	}
	totalFiles := 0
	for _, e := range entries {
		info, infoErr := e.Info()
		if infoErr == nil && info.Mode().IsRegular() && e.Type()&os.ModeSymlink == 0 {
			totalFiles++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Shared files (%d)\n================\n", totalFiles)
	count := 0
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		if count >= limit {
			continue
		}
		f, err := os.Open(filepath.Join(a.share, e.Name()))
		if err != nil {
			continue
		}
		h := sha256.New()
		_, hashErr := io.Copy(h, f)
		closeErr := f.Close()
		if hashErr != nil || closeErr != nil {
			continue
		}
		name := e.Name()
		fmt.Fprintf(&b, "%s  (%d bytes, %s)\n  Download: /files/download/%s\n", plainLine(name), info.Size(), plainLine(filepath.Ext(name)), url.PathEscape(name))
		fmt.Fprintf(&b, "  SHA-256: %s\n", hex.EncodeToString(h.Sum(nil)))
		count++
	}
	if count == 0 {
		b.WriteString("No files found.\n")
	} else if totalFiles > limit {
		fmt.Fprintf(&b, "... list limited to %d files; add ?limit=500 to show more.\n", limit)
	}
	writePlain(w, r, b.String())
}

func (a *app) plainBoard(w http.ResponseWriter, r *http.Request) {
	limit, ok := plainLimit(w, r, 20, 500)
	if !ok {
		return
	}
	a.mu.RLock()
	items := append([]message(nil), a.messages...)
	a.mu.RUnlock()
	start := len(items) - limit
	if start < 0 {
		start = 0
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Board messages (%d shown of %d)\n==============================\n", len(items)-start, len(items))
	for _, item := range items[start:] {
		fmt.Fprintf(&b, "[%s] %s: %s\n", plainLine(item.When), plainLine(item.Name), plainLine(item.Text))
	}
	if len(items) == 0 {
		b.WriteString("No messages yet.\n")
	}
	writePlain(w, r, b.String())
}

func (a *app) plainStatus(w http.ResponseWriter, r *http.Request) {
	limit, ok := plainLimit(w, r, 10, 100)
	if !ok {
		return
	}
	s := a.stats()
	if len(s.Recent) > limit {
		s.Recent = s.Recent[len(s.Recent)-limit:]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Bridge status\n=============\nStatus: %s [%s]\nUptime: %s\nRequests: %d\nVirtual-browser relays: %d\nErrors: %d\nError rate: %s\n\nRecent accesses (%d)\n", s.Status, s.Meter, s.Uptime, s.Requests, s.Relays, s.Errors, s.ErrorRate, len(s.Recent))
	for _, entry := range s.Recent {
		fmt.Fprintf(&b, "%s %s %s -> %d\n", entry.At, entry.Method, plainLine(entry.Path), entry.Status)
	}
	writePlain(w, r, b.String())
}

func plainLimit(w http.ResponseWriter, r *http.Request, defaultValue, max int) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return defaultValue, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 {
		writePlainError(w, r, 400, "limit must be a positive integer")
		return 0, false
	}
	if n > max {
		n = max
	}
	return n, true
}

func plainLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " / ")
	s = strings.ReplaceAll(s, "<", "‹")
	s = strings.ReplaceAll(s, ">", "›")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\t' {
			return -1
		}
		return r
	}, s))
}

func writePlain(w http.ResponseWriter, r *http.Request, text string) {
	name := resolvedCharset(charsetChoice(r), r.UserAgent())
	enc, label := charsetEncoder(name)
	w.Header().Set("Content-Type", "text/plain; charset="+label)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if enc == nil {
		_, _ = io.WriteString(w, text)
		return
	}
	out, err := io.ReadAll(transform.NewReader(strings.NewReader(text), encoding.ReplaceUnsupported(enc.NewEncoder())))
	if err != nil {
		http.Error(w, "Could not encode text response", 500)
		return
	}
	_, _ = w.Write(out)
}

func writePlainError(w http.ResponseWriter, r *http.Request, status int, message string) {
	name := resolvedCharset(charsetChoice(r), r.UserAgent())
	enc, label := charsetEncoder(name)
	w.Header().Set("Content-Type", "text/plain; charset="+label)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	body := []byte(message + "\n")
	if enc != nil {
		if out, err := io.ReadAll(transform.NewReader(strings.NewReader(string(body)), encoding.ReplaceUnsupported(enc.NewEncoder()))); err == nil {
			body = out
		}
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
