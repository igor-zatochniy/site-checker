package sitechecker

import (
	"html"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html/charset"
)

// largestPage is how much of a page is searched for the expected text.
const largestPage = 2 << 20

const errExpectedTextMissing = "expected text is not on the page"

// pageContains looks for a text the way a person sees it: without the tags,
// and no matter how the page breaks its lines or writes capital letters. The
// source of the page counts too, so that a tag or a code can be a sign as well.
func pageContains(page []byte, contentType, text string) bool {
	content := decodePage(page, contentType)
	wanted := plainText(text)
	return strings.Contains(plainText(content), wanted) ||
		strings.Contains(plainText(withoutTags(content, "")), wanted) ||
		strings.Contains(plainText(withoutTags(content, " ")), wanted)
}

// decodePage turns an old encoding such as windows-1251 into UTF-8.
func decodePage(page []byte, contentType string) string {
	// The end of a long page may be cut inside a letter.
	whole := page
	for cut := 0; cut < utf8.UTFMax && len(whole) > 0 && !utf8.Valid(whole); cut++ {
		whole = whole[:len(whole)-1]
	}
	if utf8.Valid(whole) {
		return string(whole)
	}
	encoding, _, _ := charset.DetermineEncoding(page, contentType)
	decoded, err := encoding.NewDecoder().Bytes(page)
	if err != nil {
		return string(page)
	}
	return string(decoded)
}

func plainText(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(html.UnescapeString(text)), " "))
}

func withoutTags(content, instead string) string {
	var text strings.Builder
	text.Grow(len(content))
	for {
		start := strings.IndexByte(content, '<')
		if start < 0 {
			break
		}
		end := strings.IndexByte(content[start:], '>')
		if end < 0 {
			break
		}
		text.WriteString(content[:start])
		text.WriteString(instead)
		content = content[start+end+1:]
	}
	text.WriteString(content)
	return text.String()
}
