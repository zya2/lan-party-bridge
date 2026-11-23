package main

import (
	"context"
	"fmt"
	stdhtml "html"
	"html/template"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const maxBrowserResponse = 2 << 20

var browserPage = template.Must(template.New("browser").Parse(`<!doctype html>
<html><head><meta charset="{{.CharsetLabel}}"><title>Virtual Browser</title></head><body>
{{if .Notice}}<table width="100%" border="1" cellpadding="4"><tr><td><b>Notice:</b> {{.Notice}}</td></tr></table>{{end}}
<h1>Virtual Browser</h1><p><a href="/">Portal</a> | <a href="/stats/">Statistics</a> | {{if .Admin}}<a href="/admin/">Admin</a>{{else if .CanLogin}}<a href="/admin/login">Admin login</a>{{else}}Guest{{end}}</p>
<p>Encoding: {{range .CharsetLinks}}<a href="{{.URL}}">{{.Label}}</a> {{end}}</p>
<form method="post" action="/browser"><p>URL: <input name="url" size="60" value="{{.Target}}"> <input type="hidden" name="mode" value="{{.Mode}}"><input type="hidden" name="offline" value="{{if .Offline}}1{{else}}0{{end}}"><input type="submit" value="Open"></p></form>
<p>Presets: <a href="/browser?url=https%3A%2F%2Fexample.com">Example</a> | <a href="/browser?url=https%3A%2F%2Fwww.wikipedia.org">Wikipedia</a></p>
<p>Mode: <a href="{{.TextModeURL}}">text</a> | <a href="{{.RawModeURL}}">raw</a> | <a href="{{.ImageModeURL}}">image</a></p>
<p><a href="/browser/cache">Cached pages</a></p><form method="post" action="/browser/offline"><input type="hidden" name="offline" value="{{if .Offline}}0{{else}}1{{end}}"><input type="hidden" name="return" value="{{.ReturnURL}}"><input type="submit" value="{{if .Offline}}Go online{{else}}Work offline{{end}}"></form>
<p>Status: {{.Stats.Status}} <tt>{{.Stats.Meter}}</tt> (errors {{.Stats.Errors}}, {{.Stats.ErrorRate}})</p>
{{if .Error}}<p><b>{{.Error}}</b></p>{{end}}
{{if .Title}}<h2>{{.Title}}</h2><p>Source: {{.Target}}</p>{{end}}
{{if .CachedAt}}<p>Cached at: {{.CachedAt.Format "2006-01-02 15:04:05"}}</p>{{end}}
{{if .Links}}<h3>Links</h3><ul>{{range .Links}}<li><a href="{{.ProxyURL}}">{{.Text}}</a> ({{.Target}})</li>{{end}}</ul>{{end}}
{{if .ImageURL}}<h3>Image view</h3><p><img src="{{.ImageURL}}" alt="Remote image"></p><p>If images are unsupported, <a href="{{.TextModeURL}}">open the text view</a>.</p>{{end}}
{{if .Text}}<h3>Page text</h3><pre>{{.Text}}</pre>{{end}}
<h3>Bookmarks and LAN links</h3><table border="1" cellpadding="4"><tr><th>Link</th></tr>{{range .Bookmarks}}<tr><td><a href="{{.Href}}">{{.Title}}</a></td></tr>{{else}}<tr><td>No bookmarks yet.</td></tr>{{end}}</table>
{{if .Admin}}<form method="post" action="/bookmarks/add"><input type="hidden" name="csrf" value="{{.CSRF}}"><p>Save link: title <input name="title" maxlength="160" value="{{.Title}}"> <input type="hidden" name="url" value="{{.Target}}"><input type="submit" value="Bookmark this page"></p></form>{{end}}
</body></html>`))

type browserLink struct{ Text, Target, ProxyURL string }
type browserData struct {
	Target, Title, Text, Error                                          string
	Mode, CharsetLabel, TextModeURL, RawModeURL, ImageModeURL, ImageURL string
	Notice, ReturnURL                                                   string
	Offline                                                             bool
	Admin                                                               bool
	CanLogin                                                            bool
	CSRF                                                                string
	CachedAt                                                            time.Time
	Stats                                                               statsSnapshot
	CharsetLinks                                                        []charsetLink
	Bookmarks                                                           []bookmarkView
	Links                                                               []browserLink
}

var (
	tagPattern      = regexp.MustCompile(`(?s)<[^>]*>`)
	commentPattern  = regexp.MustCompile(`(?s)<!--.*?-->`)
	scriptPattern   = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>`)
	stylePattern    = regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style\s*>`)
	noscriptPattern = regexp.MustCompile(`(?is)<noscript\b[^>]*>.*?</noscript\s*>`)
	titlePattern    = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title\s*>`)
	anchorPattern   = regexp.MustCompile(`(?is)<a\b([^>]*)>(.*?)</a\s*>`)
	hrefPattern     = regexp.MustCompile(`(?is)\bhref\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`)
	spacePattern    = regexp.MustCompile(`\s+`)
)

func (a *app) virtualBrowser(w http.ResponseWriter, r *http.Request) {
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if r.Method == http.MethodPost {
		if err := a.parseFormUTF8(r); err != nil {
			http.Error(w, "Invalid form", 400)
			return
		}
		mode = strings.ToLower(strings.TrimSpace(r.FormValue("mode")))
		target := strings.TrimSpace(r.FormValue("url"))
		offline := r.FormValue("offline") == "1"
		if mode != "raw" && mode != "image" {
			mode = "text"
		}
		q := url.Values{"mode": []string{mode}}
		if target != "" {
			q.Set("url", target)
		}
		if offline {
			q.Set("offline", "1")
		}
		http.Redirect(w, r, "/browser?"+q.Encode(), http.StatusSeeOther)
		return
	}
	if mode != "raw" && mode != "image" {
		mode = "text"
	}
	d := browserData{Target: strings.TrimSpace(r.URL.Query().Get("url")), Mode: mode, CharsetLabel: charsetLabel(resolvedCharset(charsetChoice(r), r.UserAgent())), CharsetLinks: makeCharsetLinks(r), Offline: a.offlineMode(r), Admin: a.isAdmin(r), CanLogin: a.mode == "party" && a.adminPassword != "" && a.adminIPAllowed(r), CSRF: a.adminCSRF(r), ReturnURL: r.URL.RequestURI(), Notice: a.getNotice(), Stats: a.stats()}
	makeModeURLs(&d)
	a.mu.RLock()
	d.Bookmarks = presentBookmarks(a.bookmarks)
	a.mu.RUnlock()
	if d.Target != "" {
		parsed, err := validateBrowserURL(d.Target)
		if err != nil {
			d.Error = err.Error()
			a.recordFailure()
		} else {
			d.Title = parsed.Host
			if d.Offline {
				lookupMode := mode
				if lookupMode == "image" {
					lookupMode = "text"
				}
				if entry, ok := a.cachedPage(parsed.String(), lookupMode); ok {
					d.Title, d.Text, d.Links, d.CachedAt = entry.Title, entry.Text, entry.Links, entry.FetchedAt
					for i := range d.Links {
						u, parseErr := url.Parse(d.Links[i].ProxyURL)
						if parseErr == nil {
							q := u.Query()
							q.Set("offline", "1")
							u.RawQuery = q.Encode()
							d.Links[i].ProxyURL = u.String()
						}
					}
				} else {
					d.Error = "This page is not available in the offline cache."
					a.recordFailure()
				}
			} else if mode == "image" {
				d.Target = parsed.String()
				d.ImageURL = "/browser/image?" + url.Values{"url": []string{parsed.String()}}.Encode()
			} else {
				a.countRelay()
				body, finalURL, err := fetchBrowserPage(parsed)
				if err != nil {
					d.Error = err.Error()
					a.recordFailure()
				} else {
					d.Target = parsed.String()
					if mode == "raw" {
						d.Title, d.Text = finalURL.Host, string(body)
					} else {
						d.Title, d.Text, d.Links = simplifyHTML(string(body), finalURL)
					}
					a.cachePage(cacheEntry{URL: parsed.String(), Mode: mode, FetchedAt: time.Now(), Title: d.Title, Text: d.Text, Links: d.Links})
				}
			}
		}
	}
	makeModeURLs(&d)
	if err := writeHTML(w, r, browserPage, d); err != nil {
		http.Error(w, "Could not render page", http.StatusInternalServerError)
	}
}

func makeModeURLs(d *browserData) {
	for mode, dest := range map[string]*string{"text": &d.TextModeURL, "raw": &d.RawModeURL, "image": &d.ImageModeURL} {
		q := url.Values{"mode": []string{mode}}
		if d.Target != "" {
			q.Set("url", d.Target)
		}
		if d.Offline {
			q.Set("offline", "1")
		}
		*dest = "/browser?" + q.Encode()
	}
}

func (a *app) virtualBrowserImage(w http.ResponseWriter, r *http.Request) {
	if a.offlineMode(r) {
		http.Error(w, "Image data is not available in the offline cache", 503)
		return
	}
	target, err := validateBrowserURL(r.URL.Query().Get("url"))
	if err != nil {
		http.Error(w, "Invalid image URL", 400)
		return
	}
	a.countRelay()
	body, _, contentType, err := fetchBrowserResource(target)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	if !(strings.HasPrefix(contentType, "image/png") || strings.HasPrefix(contentType, "image/jpeg") || strings.HasPrefix(contentType, "image/gif") || strings.HasPrefix(contentType, "image/webp")) {
		http.Error(w, "Only PNG, JPEG, GIF, and WebP images can be shown", 415)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", "inline")
	_, _ = w.Write(body)
}

func validateBrowserURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("Enter a valid absolute URL starting with http:// or https://")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("Only HTTP and HTTPS URLs are supported")
	}
	if u.User != nil {
		return nil, fmt.Errorf("URLs containing a username or password are not allowed")
	}
	if u.Port() != "" {
		if _, err := net.LookupPort("tcp", u.Port()); err != nil {
			return nil, fmt.Errorf("Invalid port")
		}
		if (u.Scheme == "http" && u.Port() != "80") || (u.Scheme == "https" && u.Port() != "443") {
			return nil, fmt.Errorf("Only the standard HTTP and HTTPS ports are supported")
		}
	}
	return u, nil
}

func fetchBrowserPage(start *url.URL) ([]byte, *url.URL, error) {
	body, finalURL, contentType, err := fetchBrowserResource(start)
	if err != nil {
		return nil, nil, err
	}
	if !strings.Contains(strings.ToLower(contentType), "text/html") && !strings.Contains(strings.ToLower(contentType), "text/plain") {
		return nil, nil, fmt.Errorf("This view supports HTML and plain text pages only")
	}
	return []byte(decodeRemoteText(body, contentType)), finalURL, nil
}

func fetchBrowserResource(start *url.URL) ([]byte, *url.URL, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	transport := &http.Transport{DialContext: safeBrowserDial}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 12 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("Too many redirects")
		}
		_, err := validateBrowserURL(req.URL.String())
		return err
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, start.String(), nil)
	if err != nil {
		return nil, nil, "", fmt.Errorf("Could not create request")
	}
	req.Header.Set("User-Agent", "LANPartyBridge/0.1 (text view)")
	req.Header.Set("Accept", "text/html,text/plain;q=0.9,*/*;q=0.1")
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, "", fmt.Errorf("Could not fetch page: %s", shortError(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, "", fmt.Errorf("Remote site returned HTTP %d", resp.StatusCode)
	}
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBrowserResponse+1))
	if err != nil {
		return nil, nil, "", fmt.Errorf("Could not read remote page")
	}
	if len(body) > maxBrowserResponse {
		return nil, nil, "", fmt.Errorf("Remote page is larger than 2 MiB")
	}
	return body, resp.Request.URL, ct, nil
}

func safeBrowserDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, candidate := range ips {
		if !publicBrowserIP(candidate.IP) {
			return nil, fmt.Errorf("Private or local network addresses are blocked")
		}
	}
	var lastErr error
	for _, candidate := range ips {
		conn, dialErr := (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(candidate.IP.String(), port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func publicBrowserIP(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		// Carrier-grade NAT and benchmarking ranges are not public destinations.
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return false
		}
		if v4[0] == 198 && (v4[1] == 18 || v4[1] == 19) {
			return false
		}
	}
	return true
}

func shortError(err error) string {
	if strings.Contains(strings.ToLower(err.Error()), "private or local") {
		return "Private or local network addresses are blocked"
	}
	if strings.Contains(strings.ToLower(err.Error()), "deadline exceeded") {
		return "The remote site timed out"
	}
	return "the site may be unavailable or unreachable"
}

func simplifyHTML(source string, base *url.URL) (string, string, []browserLink) {
	title := "Remote page"
	if m := titlePattern.FindStringSubmatch(source); len(m) > 1 {
		title = cleanHTMLText(m[1])
		if title == "" {
			title = "Remote page"
		}
	}
	anchors := anchorPattern.FindAllStringSubmatch(source, 100)
	links := make([]browserLink, 0, len(anchors))
	for _, m := range anchors {
		attrs := hrefPattern.FindStringSubmatch(m[1])
		if len(attrs) == 0 {
			continue
		}
		href := attrs[1]
		if href == "" {
			href = attrs[2]
		}
		if href == "" {
			href = attrs[3]
		}
		ref, err := url.Parse(strings.TrimSpace(href))
		if err != nil {
			continue
		}
		resolved := base.ResolveReference(ref)
		if resolved.Scheme != "http" && resolved.Scheme != "https" {
			continue
		}
		label := cleanHTMLText(m[2])
		if label == "" {
			label = resolved.String()
		}
		proxy := "/browser?" + url.Values{"url": []string{resolved.String()}}.Encode()
		links = append(links, browserLink{Text: truncateText(label, 180), Target: resolved.String(), ProxyURL: proxy})
	}
	clean := scriptPattern.ReplaceAllString(source, " ")
	clean = stylePattern.ReplaceAllString(clean, " ")
	clean = noscriptPattern.ReplaceAllString(clean, " ")
	clean = commentPattern.ReplaceAllString(clean, " ")
	clean = tagPattern.ReplaceAllString(clean, " ")
	return truncateText(title, 300), truncateText(cleanHTMLText(clean), 12000), links
}

func cleanHTMLText(s string) string {
	s = stdhtml.UnescapeString(s)
	s = spacePattern.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

func truncateText(s string, limit int) string {
	runes := []rune(s)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return s
}
