package sitechecker

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// Below this line a page with text has no room for another one.
	workFoot = reportFoot - 34
	// A caption leaves most of its characters to the numbers.
	longestWorkCaption = 480
)

// scoreNews says how the score changed. It is empty without a score.
func (l *clientLanguage) scoreNews(note WorkNote) string {
	words := l.report()
	switch {
	case note.ScoreAfter == nil:
		return ""
	case note.ScoreBefore == nil:
		return fmt.Sprintf(words.score, *note.ScoreAfter)
	case *note.ScoreBefore < *note.ScoreAfter:
		return fmt.Sprintf(words.scoreUp, *note.ScoreBefore, *note.ScoreAfter)
	case *note.ScoreBefore > *note.ScoreAfter:
		return fmt.Sprintf(words.scoreDown, *note.ScoreBefore, *note.ScoreAfter)
	}
	return fmt.Sprintf(words.scoreSame, *note.ScoreAfter)
}

// workInShort goes into the message with the file: the score and the first
// things that were done.
func (l *clientLanguage) workInShort(note WorkNote) string {
	var short strings.Builder
	if news := l.scoreNews(note); news != "" {
		short.WriteString(news + ".\n\n")
	}
	done := items(note.Done)
	if len(done) == 0 {
		return short.String()
	}
	short.WriteString(l.report().done + ":\n")
	for index, item := range done {
		line := "• " + item + "\n"
		if utf8.RuneCountInString(short.String()+line) > longestWorkCaption {
			if index > 0 {
				short.WriteString("…\n")
				break
			}
			room := longestWorkCaption - utf8.RuneCountInString(short.String()) - 4
			line = "• " + strings.TrimSpace(string([]rune(item)[:room])) + "…\n"
		}
		short.WriteString(line)
	}
	return short.String() + "\n"
}

// workPages come first: the client pays for the work, and the numbers behind it
// show how the sites ran.
func workPages(next func() *reportSheet, total SiteMonth) {
	page := next()
	language, words, note, sites := page.language, page.words, page.report.Work, page.report.Sites
	if len(sites) > 1 {
		page.client()
	} else {
		page.site(sites[0])
	}
	type list struct {
		title string
		lines []string
	}
	var lists []list
	for _, part := range []list{{words.done, items(note.Done)}, {words.next, items(note.Next)}} {
		if len(part.lines) > 0 {
			lists = append(lists, part)
		}
	}
	switch headline := language.scoreNews(note); {
	case headline != "":
		page.headline(headline)
		page.score(note)
	case len(lists) > 0:
		page.headline(lists[0].title)
		lists[0].title = ""
	default:
		page.y -= 20
	}
	for _, part := range lists {
		page = page.list(next, part.title, part.lines)
	}
	if note.Offer != "" {
		page = page.offer(next, words.offer, note.Offer)
	}
	// The two main numbers, if there is room. They come again on the next page.
	const numbers = 140
	if page.y+numbers > workFoot {
		return
	}
	news, uptime, site := language.headlineOfMany(sites), uptimeTogether(sites), total
	if len(sites) == 1 {
		news, uptime, site = language.headline(sites[0]), sites[0].stats(), sites[0]
	}
	page.y += 38
	page.section(news)
	page.y += 2
	page.calm = true
	page.cards(uptime, site)
}

// score draws both scores on a line from 0 to 100.
func (s *reportSheet) score(note WorkNote) {
	fonts := reportFonts()
	const height, radius = 12.0, 3.0
	at := func(score int) float64 { return reportWidth * float64(score) / highestScore }
	s.y += 2
	s.roundBox(reportBlueSoft, reportMargin, s.y, reportWidth, height, radius)
	after := *note.ScoreAfter
	if note.ScoreBefore == nil || *note.ScoreBefore == after {
		if after > 0 {
			s.roundBox(reportBlue, reportMargin, s.y, max(2*radius, at(after)), height, radius)
		}
		s.y += height
		return
	}
	before := *note.ScoreBefore
	low, high := min(before, after), max(before, after)
	// What was won is blue, and what was lost is orange.
	kept, moved := reportRule, reportBlue
	if after < before {
		kept, moved = reportBlue, reportOrangeSoft
	}
	start := max(0, at(low)-radius)
	s.roundBox(moved, reportMargin+start, s.y, max(2*radius, at(high)-start), height, radius)
	if low > 0 {
		s.box(kept, reportMargin+radius, s.y, max(0, at(low)-radius), height)
		s.roundBox(kept, reportMargin, s.y, 2*radius, height, radius)
	}
	// The lower score is on the left. The one that counts now stands out.
	first, second := fmt.Sprintf(s.words.scoreWas, before), fmt.Sprintf(s.words.scoreIs, after)
	font, otherFont, color, otherColor := fonts.text, fonts.strong, reportMuted, reportInk
	if after < before {
		first, second, font, otherFont, color, otherColor = second, first, otherFont, font, otherColor, color
	}
	left := max(0, at(low)-font.width(first, 10.5))
	right := max(left+font.width(first, 10.5)+12, at(high)-otherFont.width(second, 10.5))
	right = min(right, reportWidth-otherFont.width(second, 10.5))
	s.y += height + 15
	s.text(font, 10.5, color, reportMargin+left, s.y, first)
	s.text(otherFont, 10.5, otherColor, reportMargin+right, s.y, second)
}

// list draws the items one below the other and goes on with another page if it
// has to. Without a title it stands right below the headline.
func (s *reportSheet) list(next func() *reportSheet, title string, lines []string) *reportSheet {
	fonts := reportFonts()
	const size, row, gap, indent = 12.0, 17.0, 6.0, 14.0
	page := s
	if title != "" {
		// A title does not stand alone at the end of a page.
		if page.y+34+2*row > workFoot {
			page = next()
		}
		page.y += 34
		page.section(title)
	}
	page.y += 10
	for _, line := range lines {
		for index, part := range fonts.text.wrap(line, size, reportWidth-indent) {
			if page.y > workFoot {
				page = next()
			}
			if index == 0 {
				page.roundBox(reportBlue, reportMargin, page.y-7, 5, 5, 1.5)
			}
			page.text(fonts.text, size, reportInk, reportMargin+indent, page.y, part)
			page.y += row
		}
		page.y += gap
	}
	page.y -= row + gap - 4
	return page
}

// offer is a box of its own, so that nobody misses it.
func (s *reportSheet) offer(next func() *reportSheet, title, text string) *reportSheet {
	fonts := reportFonts()
	const size, row, pad = 12.0, 17.0, 16.0
	var lines []string
	for _, paragraph := range strings.Split(text, "\n") {
		if paragraph = strings.TrimSpace(paragraph); paragraph != "" {
			lines = append(lines, fonts.text.wrap(paragraph, size, reportWidth-2*pad)...)
		}
	}
	height := 2*pad + 16 + float64(len(lines))*row
	page := s
	if page.y+24+height > reportFoot-24 {
		page = next()
	}
	page.y += 24
	page.roundBox(reportBlueSoft, reportMargin, page.y, reportWidth, height, 8)
	page.text(fonts.title, 15, reportInk, reportMargin+pad, page.y+pad+10, title)
	for index, line := range lines {
		page.text(fonts.text, size, reportInk, reportMargin+pad, page.y+pad+32+float64(index)*row, line)
	}
	page.y += height
	return page
}
