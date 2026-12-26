package polyfill

import "strings"

type upstream struct {
	name     string
	urlHosts []string
}

// upstreams are the catalog hosts known by address, shared by every polyfill. One without an address runs wherever its operator put it.
var upstreams = []upstream{
	{name: "alibaba", urlHosts: []string{"dashscope-intl.aliyuncs.com", "dashscope.aliyuncs.com"}},
	{name: "anthropic", urlHosts: []string{"api.anthropic.com"}},
	{name: "deepseek", urlHosts: []string{"api.deepseek.com"}},
	{name: "google", urlHosts: []string{"generativelanguage.googleapis.com"}},
	{name: "minimax", urlHosts: []string{"api.minimax.io"}},
	{name: "mistral", urlHosts: []string{"api.mistral.ai"}},
	{name: "moonshotai", urlHosts: []string{"api.moonshot.ai"}},
	{name: "ollama-cloud", urlHosts: []string{"ollama.com"}},
	{name: "ollama-self"},
	{name: "openai", urlHosts: []string{
		"api.openai.com",
		// The data residency regions: https://developers.openai.com/api/docs/guides/data-residency
		"us.api.openai.com", "eu.api.openai.com", "au.api.openai.com", "ca.api.openai.com", "jp.api.openai.com",
		"in.api.openai.com", "sg.api.openai.com", "kr.api.openai.com", "gb.api.openai.com", "ae.api.openai.com",
	}},
	{name: "xiaomi", urlHosts: []string{"api.xiaomimimo.com"}},
}

// ListedHost returns the catalog name of the known upstream that a host with the catalog name host and the address baseURL is: host itself when it names one, else the one baseURL points to (any scheme, port, path, user info or letter case), else "".
func ListedHost(host, baseURL string) string {
	for i := range upstreams {
		if upstreams[i].name == host {
			return host
		}
	}
	address := urlHost(baseURL)
	for i := range upstreams {
		for _, h := range upstreams[i].urlHosts {
			if strings.EqualFold(h, address) {
				return upstreams[i].name
			}
		}
	}
	return ""
}

// urlHost returns the host of rawURL without its port or userinfo, by slicing rather than url.Parse: the server looks it up on every request.
func urlHost(rawURL string) string {
	_, rest, ok := strings.Cut(rawURL, "://")
	if !ok {
		rest = rawURL
	}
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		rest = rest[i+1:]
	}
	if i := strings.LastIndexByte(rest, ':'); i >= 0 && !strings.Contains(rest[i:], "]") {
		rest = rest[:i]
	}
	return rest
}
