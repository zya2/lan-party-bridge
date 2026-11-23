package main

import (
	"bytes"
	"fmt"
	"html/template"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/transform"
)

const charsetCookie = "lanbridge_charset"

var metaCharsetPattern = regexp.MustCompile(`(?i)charset\s*=\s*["']?([a-z0-9._-]+)`)

func validCharset(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "utf-8", "utf8":
		return "utf-8"
	case "shift_jis", "shift-jis", "sjis":
		return "shift_jis"
	case "euc-jp", "euc_jp":
		return "euc-jp"
	case "auto":
		return "auto"
	default:
		return ""
	}
}

func charsetChoice(r *http.Request) string {
	if name := validCharset(r.URL.Query().Get("charset")); name != "" {
		return name
	}
	if c, err := r.Cookie(charsetCookie); err == nil {
		if name := validCharset(c.Value); name != "" {
			return name
		}
	}
	return "auto"
}

func resolvedCharset(choice, userAgent string) string {
	if choice != "auto" {
		return choice
	}
	if isLegacy(userAgent) {
		return "shift_jis"
	}
	return "utf-8"
}

func charsetEncoder(name string) (encoding.Encoding, string) {
	switch name {
	case "shift_jis":
		return japanese.ShiftJIS, "Shift_JIS"
	case "euc-jp":
		return japanese.EUCJP, "EUC-JP"
	default:
		return nil, "UTF-8"
	}
}

func writeHTML(w http.ResponseWriter, r *http.Request, tmpl *template.Template, data any) error {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return err
	}
	return writeEncodedHTML(w, r, buf.Bytes())
}

func writeEncodedHTML(w http.ResponseWriter, r *http.Request, source []byte) error {
	name := resolvedCharset(charsetChoice(r), r.UserAgent())
	enc, label := charsetEncoder(name)
	w.Header().Set("Content-Type", "text/html; charset="+label)
	if enc == nil {
		_, err := w.Write(source)
		return err
	}
	// Replace characters absent from the selected legacy encoding with '?' safely.
	out, err := io.ReadAll(transform.NewReader(bytes.NewReader(source), encoding.ReplaceUnsupported(enc.NewEncoder())))
	if err != nil {
		return err
	}
	_, err = w.Write(out)
	return err
}

func (a *app) parseFormUTF8(r *http.Request) error {
	if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		return r.ParseForm()
	}
	const maxFormBody = 1 << 20
	body, err := io.ReadAll(io.LimitReader(r.Body, maxFormBody+1))
	if err != nil {
		return err
	}
	if len(body) > maxFormBody {
		return fmt.Errorf("form is too large")
	}
	values, err := url.ParseQuery(string(body))
	if err != nil {
		return err
	}
	charset := resolvedCharset(charsetChoice(r), r.UserAgent())
	decoded := make(url.Values, len(values))
	for key, items := range values {
		newKey := decodeInput(key, charset)
		for _, item := range items {
			decoded.Add(newKey, decodeInput(item, charset))
		}
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return err
	}
	r.PostForm = decoded
	r.Form = make(url.Values)
	for k, v := range query {
		r.Form[k] = append(r.Form[k], v...)
	}
	for k, v := range decoded {
		r.Form[k] = append(r.Form[k], v...)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return nil
}

func decodeInput(raw string, name string) string {
	enc, _ := charsetEncoder(name)
	if enc == nil {
		return strings.ToValidUTF8(raw, "�")
	}
	out, _, err := transform.Bytes(enc.NewDecoder(), []byte(raw))
	if err != nil { // Keep successfully decoded text and replace any malformed tail rather than propagating invalid bytes.
		return strings.ToValidUTF8(string(out), "�")
	}
	return strings.ToValidUTF8(string(out), "�")
}

func charsetLabel(name string) string { _, label := charsetEncoder(name); return label }

// decodeRemoteText honors an HTTP charset or HTML meta charset. For pages that
// omit both, valid UTF-8 is preferred, with Shift_JIS as a Japanese legacy fallback.
func decodeRemoteText(body []byte, contentType string) string {
	label := ""
	if _, params, err := mime.ParseMediaType(contentType); err == nil {
		label = strings.ToLower(params["charset"])
	}
	if label == "" {
		sample := body
		if len(sample) > 4096 {
			sample = sample[:4096]
		}
		if m := metaCharsetPattern.FindSubmatch(sample); len(m) > 1 {
			label = strings.ToLower(string(m[1]))
		}
	}
	if label == "" {
		if utf8.Valid(body) {
			return string(body)
		}
		label = "shift_jis"
	}
	var enc encoding.Encoding
	switch label {
	case "shift_jis", "shift-jis", "sjis", "windows-31j", "cp932":
		enc = japanese.ShiftJIS
	case "euc-jp", "euc_jp":
		enc = japanese.EUCJP
	case "iso-2022-jp":
		enc = japanese.ISO2022JP
	case "utf-8", "utf8":
		return strings.ToValidUTF8(string(body), "�")
	default:
		return strings.ToValidUTF8(string(body), "�")
	}
	out, _, _ := transform.Bytes(enc.NewDecoder(), body)
	return strings.ToValidUTF8(string(out), "�")
}
