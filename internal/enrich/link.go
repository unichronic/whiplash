package enrich

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Links that may do something when opened (one-time logins, email
// confirmations, unsubscribes, invites, payments) are never fetched: they
// are described by their site alone.
var risky = regexp.MustCompile(`(?i)(log-?in|sign-?in|sign_in|verif|confirm|unsubscribe|reset|password|otp|token|magic|oauth|auth|session|activate|invite|join|checkout|payment|/pay\b|pay\.|upi:|wallet)`)

var errBlocked = errors.New("not a public address")

// linkClient fetches only public internet addresses: no home network, no
// loopback (checked on the resolved IP, redirects included), no cookies,
// no proxy, small reads.
var linkClient = &http.Client{
	Timeout: 8 * time.Second,
	Transport: &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
			host, _, _ := net.SplitHostPort(address)
			if ip := net.ParseIP(host); ip == nil || !public(ip) {
				return errBlocked
			}
			return nil
		}}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
		MaxIdleConns:          2,
		IdleConnTimeout:       30 * time.Second,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 || risky.MatchString(req.URL.String()) {
			return http.ErrUseLastResponse
		}
		return nil
	},
}

var cgnat = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

func public(ip net.IP) bool {
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() || cgnat.Contains(ip))
}

// DescribeLink returns "title — description (site)" for a public web page,
// or just the site for links it won't open. It reads at most 256 KB.
func DescribeLink(ctx context.Context, raw string) (string, error) {
	u, err := url.Parse(strings.TrimRight(raw, ".,;:!?)\"'"))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", fmt.Errorf("not a web link")
	}
	site := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	switch {
	case site == "chat.whatsapp.com":
		return "WhatsApp group invite (chat.whatsapp.com)", nil
	case risky.MatchString(u.String()):
		return site, nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 15) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131 Mobile Safari/537.36")
	req.Header.Set("Accept", "text/html,*/*;q=0.5")
	res, err := linkClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode >= 400 {
		return site, nil // e.g. a login wall: the site is all we can say
	}
	if ct := res.Header.Get("Content-Type"); !strings.Contains(ct, "html") {
		name := u.Path[strings.LastIndex(u.Path, "/")+1:]
		return strings.TrimSpace(fmt.Sprintf("%s file %s (%s)", kindOf(ct), name, site)), nil
	}
	b, _ := io.ReadAll(io.LimitReader(res.Body, 256<<10))
	title, desc := pageInfo(string(b))
	switch {
	case title == "" && desc == "":
		return site, nil
	case desc == "" || strings.EqualFold(desc, title):
		return clip(title, 140) + " (" + site + ")", nil
	case title == "":
		return clip(desc, 200) + " (" + site + ")", nil
	}
	return clip(title, 120) + " — " + clip(desc, 160) + " (" + site + ")", nil
}

func kindOf(contentType string) string {
	switch {
	case strings.Contains(contentType, "pdf"):
		return "PDF"
	case strings.HasPrefix(contentType, "image/"):
		return "image"
	case strings.HasPrefix(contentType, "video/"):
		return "video"
	}
	return "a"
}

var (
	titleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	metaRe  = regexp.MustCompile(`(?is)<meta\s[^>]*>`)
	attrRe  = regexp.MustCompile(`(?is)(property|name|content)\s*=\s*("([^"]*)"|'([^']*)')`)
)

// pageInfo prefers Open Graph tags (what link previews use), then <title>
// and the meta description.
func pageInfo(page string) (title, desc string) {
	meta := map[string]string{}
	for _, tag := range metaRe.FindAllString(page, 200) {
		var key, content string
		for _, a := range attrRe.FindAllStringSubmatch(tag, -1) {
			v := a[3] + a[4]
			switch strings.ToLower(a[1]) {
			case "property", "name":
				key = strings.ToLower(v)
			case "content":
				content = v
			}
		}
		if key != "" && content != "" && meta[key] == "" {
			meta[key] = content
		}
	}
	clean := func(s string) string { return strings.Join(strings.Fields(html.UnescapeString(s)), " ") }
	title = clean(firstOf(meta["og:title"], meta["twitter:title"]))
	if title == "" {
		if m := titleRe.FindStringSubmatch(page); m != nil {
			title = clean(m[1])
		}
	}
	desc = clean(firstOf(meta["og:description"], meta["twitter:description"], meta["description"]))
	return title, desc
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
