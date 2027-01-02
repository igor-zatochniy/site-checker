package sitechecker

import (
	"cmp"
	"fmt"
	"image"
	"slices"
	"strconv"
	"strings"
	"time"
)

const projectURL = "https://github.com/igor-zatochniy/site-checker"

// The colors of the sheet in the panel.
var (
	reportInk        = pdfColor{0x10, 0x13, 0x2b}
	reportText       = pdfColor{0x3b, 0x40, 0x60}
	reportMuted      = pdfColor{0x5a, 0x5f, 0x7d}
	reportRule       = pdfColor{0xc9, 0xcd, 0xe4}
	reportBlue       = pdfColor{0x21, 0x37, 0xe8}
	reportBlueSoft   = pdfColor{0xec, 0xee, 0xfb}
	reportOrange     = pdfColor{0xff, 0x6b, 0x2c}
	reportOrangeSoft = pdfColor{0xff, 0xd3, 0xbf}
)

const (
	reportMargin     = 48.0
	reportWidth      = pdfPageWidth - 2*reportMargin
	reportLogoWidth  = 170.0
	reportLogoHeight = 40.0
	reportFoot       = pdfPageHeight - 46
)

// ReportLook is what the person chose for all reports.
type ReportLook struct {
	Logo   image.Image
	Name   string
	Signed bool // mentions Site Checker at the bottom
}

// reportSheet draws from the top down and remembers how far it came.
type reportSheet struct {
	pdfPage
	language *clientLanguage
	words    *reportWords
	zone     *time.Location
	report   clientReport
	y        float64
	// calm keeps the color of an outage for the page that explains it.
	calm bool
}

func (s *reportSheet) head(look ReportLook, month string) {
	fonts := reportFonts()
	height, x := 20.0, reportMargin
	if look.Logo != nil {
		size := look.Logo.Bounds().Size()
		scale := min(reportLogoWidth/float64(size.X), reportLogoHeight/float64(size.Y))
		width := float64(size.X) * scale
		height = max(height, float64(size.Y)*scale)
		s.picture(look.Logo, x, s.y+(height-float64(size.Y)*scale)/2, width, float64(size.Y)*scale)
		x += width + 14
	}
	line := s.y + height/2 + 5
	room := reportMargin + reportWidth - x - fonts.text.width(month, 11) - 20
	name := look.Name
	if name == "" && look.Logo == nil {
		name = s.words.title
		if len(s.report.Sites) > 1 {
			name = s.words.titleOfMany
		}
	}
	s.text(fonts.title, 14, reportInk, x, line, fonts.title.fit(name, 14, room))
	s.textRight(fonts.text, 11, reportText, reportMargin+reportWidth, line, month)
	s.y += height + 34
}

// site names the site, and its owner on the other side.
func (s *reportSheet) site(site SiteMonth) {
	fonts := reportFonts()
	room := reportWidth
	if client := s.report.Client; client != "" && !strings.EqualFold(client, siteName(site.URL)) {
		client = fonts.text.fit(client, 11, reportWidth/2)
		s.textRight(fonts.text, 11, reportText, reportMargin+reportWidth, s.y, client)
		room -= fonts.text.width(client, 11) + 20
	}
	name := fonts.strong.fit(siteName(site.URL), 14, room)
	s.text(fonts.strong, 14, reportBlue, reportMargin, s.y, name)
	s.link(site.URL, reportMargin, s.y-12, fonts.strong.width(name, 14), 16)
	s.y += 34
}

func (s *reportSheet) headline(headline string) {
	fonts := reportFonts()
	for _, line := range fonts.title.wrap(headline, 28, reportWidth) {
		s.text(fonts.title, 28, reportInk, reportMargin, s.y, line)
		s.y += 33
	}
	s.y -= 9
}

func (s *reportSheet) say(headline, story string) {
	fonts := reportFonts()
	s.headline(headline)
	for _, line := range fonts.text.wrap(story, 12, reportWidth) {
		s.text(fonts.text, 12, reportText, reportMargin, s.y, line)
		s.y += 17
	}
	s.y += 6
}

// cards are the two numbers that count, about one site or about all of them.
func (s *reportSheet) cards(uptime PeriodStats, site SiteMonth) {
	fonts := reportFonts()
	const gap, height = 12.0, 74.0
	width := (reportWidth - gap) / 2
	card := func(x float64, color pdfColor, big, label string) {
		s.roundBox(color, x, s.y, width, height, 8)
		s.text(fonts.title, 28, reportInk, x+16, s.y+38, big)
		s.text(fonts.text, 11, reportInk, x+16, s.y+58, fonts.text.fit(label, 11, width-32))
	}
	first, second := reportBlueSoft, reportBlueSoft
	if len(site.Outages) > 0 && !s.calm {
		first = reportOrange
	}
	label := s.words.uptime
	if len(s.report.Sites) > 1 && site.URL == "" {
		label = s.words.columns[1]
	}
	card(reportMargin, first, s.language.uptime(uptime), label)
	if !s.report.shows(reportPartSpeed) {
		card(reportMargin+width+gap, second, s.language.brief(site.downtime()), s.words.downtime)
	} else {
		if site.AverageMS > slowAnswerMS {
			second = reportOrangeSoft
		}
		card(reportMargin+width+gap, second, s.language.answerOf(site), s.words.average)
	}
	s.y += height + 14
}

// figures are the numbers that need no picture.
func (s *reportSheet) figures(site SiteMonth) {
	fonts, language := reportFonts(), s.language
	const gap, height = 12.0, 46.0
	figures := [][2]string{
		{s.words.checks, language.number(site.Checks)},
		{s.words.outageCount, language.number(len(site.Outages))},
		{s.words.coverage, language.share(site.Covered)},
		{s.words.pace, language.brief(time.Duration(site.IntervalSeconds) * time.Second)},
	}
	columns := 2
	if s.report.shows(reportPartSpeed) {
		longest := "–"
		if site.SlowestMS > 0 {
			longest = language.answer(float64(site.SlowestMS))
		}
		figures = slices.Insert(figures, 2, [2]string{s.words.downtime, language.brief(site.downtime())}, [2]string{s.words.longest, longest})
		columns = 3
	}
	width := (reportWidth - gap*float64(columns-1)) / float64(columns)
	for index, figure := range figures {
		x := reportMargin + float64(index%columns)*(width+gap)
		y := s.y + float64(index/columns)*height
		s.box(reportRule, x, y, width, 0.75)
		s.text(fonts.text, 9.5, reportMuted, x, y+16, fonts.text.fit(figure[0], 9.5, width))
		s.text(fonts.strong, 14, reportInk, x, y+34, figure[1])
	}
	s.y += 2*height + 22
}

func (s *reportSheet) section(title string) {
	s.text(reportFonts().title, 15, reportInk, reportMargin, s.y, title)
	s.y += 12
}

// days draws a bar for each day. A bar of a day with an outage reaches the top,
// so it stands out in black and white as well.
func (s *reportSheet) days(site SiteMonth) {
	if !s.report.shows(reportPartDays) {
		return
	}
	fonts, speed := reportFonts(), s.report.shows(reportPartSpeed)
	const height, gap = 54.0, 3.0
	s.section(s.words.daily)
	// Fast answers stay low, so that a slow day is easy to see.
	peak := 600.0
	for _, day := range site.Days {
		peak = max(peak, day.AverageMS)
	}
	s.bars(site, reportMargin, reportWidth, height, gap, func(day MonthDay) float64 {
		if !speed {
			return 0.4
		}
		return max(0.11, day.AverageMS/peak*0.7)
	})
	step := barStep(site, reportWidth, gap)
	for index := 0; index < len(site.Days); index += 7 {
		day := site.firstDay(s.zone).AddDate(0, 0, index)
		label := strconv.Itoa(day.Day())
		if !site.FirstDay.IsZero() {
			label = s.language.momentOf(day, day, s.zone).day
		}
		s.text(fonts.text, 9, reportMuted, reportMargin+float64(index)*step, s.y+height+13, label)
	}
	s.y += height + 29
	var notes []string
	if speed {
		notes = append(notes, s.words.dailyNote)
	}
	if len(site.Outages) > 0 {
		notes = append(notes, s.words.outageNote)
	}
	s.text(fonts.text, 9.5, reportMuted, reportMargin, s.y, fonts.text.fit(strings.Join(notes, " "), 9.5, reportWidth))
	s.y += 32
}

// barStep is the way from one bar to the next. A few days do not fill the page
// with wide blocks.
func barStep(site SiteMonth, width, gap float64) float64 {
	return min(24, (width+gap)/float64(max(1, len(site.Days))))
}

// bars draws the days of a site side by side. The function says how much of the
// height an ordinary day takes.
func (s *reportSheet) bars(site SiteMonth, x, width, height, gap float64, part func(day MonthDay) float64) {
	first, step := site.firstDay(s.zone), barStep(site, width, gap)
	for index, day := range site.Days {
		left := x + float64(index)*step
		start, end := first.AddDate(0, 0, index), first.AddDate(0, 0, index+1)
		down := slices.ContainsFunc(site.Outages, func(outage SiteOutage) bool {
			return outage.From.Before(end) && outage.To.After(start)
		})
		switch {
		case down:
			s.roundBox(reportOrange, left, s.y, step-gap, height, 1.5)
		case day.Checks == 0:
			s.box(reportRule, left, s.y+height-1.5, step-gap, 1.5)
		default:
			tall := part(day) * height
			s.roundBox(reportBlue, left, s.y+height-tall, step-gap, tall, 1.5)
		}
	}
}

func (s *reportSheet) outages(site SiteMonth) {
	if len(site.Outages) == 0 || !s.report.shows(reportPartOutages) {
		return
	}
	fonts, language := reportFonts(), s.language
	const row = 19.0
	s.section(s.words.outageList)
	// The table and the lines below it end above the foot of the page.
	room := int((reportFoot - 26 - 32 - s.y) / row)
	listed := slices.Clone(site.Outages)
	if room = min(room, reportedOutages); len(listed) > room {
		slices.SortFunc(listed, func(a, b SiteOutage) int { return cmp.Compare(b.span(), a.span()) })
		listed = listed[:max(1, room)]
		slices.SortFunc(listed, func(a, b SiteOutage) int { return a.From.Compare(b.From) })
	}
	for _, outage := range listed {
		s.box(reportRule, reportMargin, s.y, reportWidth, 0.75)
		line := s.y + 13.5
		start, end := language.momentOf(outage.From, outage.From, s.zone), language.momentOf(outage.To, outage.To, s.zone)
		times := start.clock + "–" + end.clock
		switch {
		case outage.Open:
			times = start.clock + ", " + s.words.notOver
		case start.day != end.day:
			times += ", " + end.day
		}
		s.text(fonts.strong, 10.5, reportInk, reportMargin, line, start.day)
		s.text(fonts.text, 10.5, reportInk, reportMargin+100, line, fonts.text.fit(times, 10.5, 160))
		s.text(fonts.strong, 10.5, reportInk, reportMargin+268, line, language.brief(outage.span()))
		s.textRight(fonts.text, 10.5, reportText, reportMargin+reportWidth, line, fonts.text.fit(language.reason(outage), 10.5, reportWidth-268-80))
		s.y += row
	}
	s.box(reportRule, reportMargin, s.y, reportWidth, 0.75)
	var notes []string
	if hidden := len(site.Outages) - len(listed); hidden > 0 {
		notes = append(notes, fmt.Sprintf(s.words.moreOutages, language.number(hidden)))
	}
	notes = append(notes, fmt.Sprintf(s.words.zone, zoneName(s.zone, site.To)))
	s.y += 15
	s.text(fonts.text, 9.5, reportMuted, reportMargin, s.y, fonts.text.fit(strings.Join(notes, " "), 9.5, reportWidth))
}

func (s *reportSheet) foot(site SiteMonth, signed bool, number, pages int) {
	fonts := reportFonts()
	s.box(reportRule, reportMargin, reportFoot-16, reportWidth, 0.75)
	period := fmt.Sprintf("%s, %s", s.language.count(site.Checks, s.words.checkForms), s.language.period(site, s.zone))
	s.text(fonts.text, 9.5, reportMuted, reportMargin, reportFoot, period)
	if pages > 1 {
		page := fmt.Sprintf("%d / %d", number, pages)
		s.text(fonts.text, 9.5, reportMuted, (pdfPageWidth-fonts.text.width(page, 9.5))/2, reportFoot, page)
	}
	if !signed {
		return
	}
	width := fonts.text.width(s.words.signature, 9.5)
	right := reportMargin + reportWidth
	s.text(fonts.text, 9.5, reportMuted, right-width, reportFoot, s.words.signature)
	// The four bars of the logo.
	for index, height := range []float64{5, 6.5, 9.5, 5.8} {
		color := reportBlue
		if index == 2 {
			color = reportOrange
		}
		s.box(color, right-width-18+float64(index)*2.9, reportFoot-height+0.5, 1.8, height)
	}
	s.link(projectURL, right-width-18, reportFoot-10, width+18, 14)
}
