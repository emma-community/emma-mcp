package testutil

import (
	"html"
	"regexp"
)

// PageLink is one link of a page: its text and its href, unescaped.
type PageLink struct{ Label, URL string }

var anchor = regexp.MustCompile(`(?s)<a\s[^>]*href="([^"]*)"[^>]*>(.*?)</a>`)

// PageLinks are the links of the HTML page, in the order they appear: the
// sign-in page of a login is read this way by the tests, as a browser reads
// it.
func PageLinks(page string) []PageLink {
	var out []PageLink
	for _, m := range anchor.FindAllStringSubmatch(page, -1) {
		out = append(out, PageLink{Label: html.UnescapeString(m[2]), URL: html.UnescapeString(m[1])})
	}
	return out
}
