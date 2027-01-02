package sitechecker

import (
	"fmt"
	"slices"
	"time"
)

// clientReport is what one file tells: about all sites of a client, or about
// one site.
type clientReport struct {
	// Client is a name. It is empty for a site that belongs to nobody.
	Client string
	// Without names the parts that this client does not get.
	Without []string
	Sites   []SiteMonth
	// Work is what a person wrote. It has a page of its own before the numbers.
	Work WorkNote
	// First means that the report begins on the first day and not with a month.
	First bool
}

func (c clientReport) shows(part string) bool { return !slices.Contains(c.Without, part) }

// togetherOf adds up several sites. Each of them counts the same in the average
// answer, no matter how often it is checked.
func togetherOf(sites []SiteMonth) SiteMonth {
	total := SiteMonth{Covered: 1, Outages: []SiteOutage{}}
	answered := 0
	for index, site := range sites {
		if index == 0 || site.From.Before(total.From) {
			total.From = site.From
		}
		if index == 0 || site.To.After(total.To) {
			total.To = site.To
		}
		total.Checks += site.Checks
		total.Failed += site.Failed
		total.Outages = append(total.Outages, site.Outages...)
		total.Covered = min(total.Covered, site.Covered)
		if site.Checks > site.Failed {
			answered++
			total.AverageMS += site.AverageMS
		}
	}
	if answered > 0 {
		total.AverageMS /= float64(answered)
	}
	return total
}

// uptimeTogether is the average of the sites, so that one of them that is
// checked more often does not hide the others.
func uptimeTogether(sites []SiteMonth) PeriodStats {
	stats := togetherOf(sites).stats()
	stats.UptimePercent = 0
	for _, site := range sites {
		stats.UptimePercent += site.stats().UptimePercent / float64(len(sites))
	}
	return stats
}

// monthlyReport makes the PDF: what was done if a person wrote it, a page about
// all sites if there are several, and a page for each of them.
func monthlyReport(report clientReport, language *clientLanguage, look ReportLook, zone *time.Location) []byte {
	month := language.periodOf(report, zone)
	var sheets []*reportSheet
	sheet := func() *reportSheet {
		sheet := &reportSheet{language: language, words: language.report(), zone: zone, report: report, y: 44}
		sheet.head(look, capitalized(month))
		sheets = append(sheets, sheet)
		return sheet
	}
	name, total := siteName(report.Sites[0].URL), togetherOf(report.Sites)
	if !report.Work.empty() {
		workPages(sheet, total)
	}
	if len(report.Sites) > 1 {
		name = report.Client
		first := sheet()
		first.client()
		first.say(language.headlineOfMany(report.Sites), language.storyOfMany(report.Sites, zone, report.shows(reportPartSpeed)))
		first.cards(uptimeTogether(report.Sites), total)
		for sites := first.table(report.Sites); len(sites) > 0; {
			next := sheet()
			next.client()
			sites = next.table(sites)
		}
		sheets[len(sheets)-1].months(report.Sites)
	}
	overview := len(sheets)
	for _, site := range report.Sites {
		page := sheet()
		page.site(site)
		page.say(language.headline(site), language.story(site, zone, report.shows(reportPartSpeed)))
		page.cards(site.stats(), site)
		page.figures(site)
		page.days(site)
		page.outages(site)
	}
	pages := make([]*pdfPage, len(sheets))
	for index, sheet := range sheets {
		covers := total
		if index >= overview {
			covers = report.Sites[index-overview]
		}
		sheet.foot(covers, look.Signed, index+1, len(sheets))
		pages[index] = &sheet.pdfPage
	}
	return pdfDocument(pages, fmt.Sprintf("%s, %s", name, month), look.Name, language.Code, total.To)
}

// client names the reader above the news about all sites.
func (s *reportSheet) client() {
	fonts := reportFonts()
	s.text(fonts.strong, 14, reportBlue, reportMargin, s.y, fonts.strong.fit(s.report.Client, 14, reportWidth))
	s.y += 34
}

// months shows the days of all sites, one below the other, if there is room.
func (s *reportSheet) months(sites []SiteMonth) {
	const row, names, height = 24.0, 150.0, 14.0
	if !s.report.shows(reportPartDays) || s.y+36+float64(len(sites))*row+20 > reportFoot-26 {
		return
	}
	fonts, fell := reportFonts(), false
	s.y += 36
	s.section(s.words.daily)
	s.y += 6
	for _, site := range sites {
		s.text(fonts.text, 10.5, reportInk, reportMargin, s.y+height-2, fonts.text.fit(siteName(site.URL), 10.5, names-14))
		s.bars(site, reportMargin+names, reportWidth-names, height, 3, func(MonthDay) float64 { return 0.4 })
		fell = fell || len(site.Outages) > 0
		s.y += row
	}
	if fell {
		s.text(fonts.text, 9.5, reportMuted, reportMargin, s.y+8, s.words.outageNote)
	}
}

// table lists the sites and returns those that need another page.
func (s *reportSheet) table(sites []SiteMonth) []SiteMonth {
	fonts, language := reportFonts(), s.language
	const row = 24.0
	speed := s.report.shows(reportPartSpeed)
	// The right ends of the columns with the numbers.
	ends := []float64{255, 312, 410, reportWidth}
	if !speed {
		ends = []float64{310, 395, reportWidth}
	}
	s.y += 14
	s.text(fonts.text, 9.5, reportMuted, reportMargin, s.y, s.words.columns[0])
	for index, end := range ends {
		s.textRight(fonts.text, 9.5, reportMuted, reportMargin+end, s.y, s.words.columns[index+1])
	}
	s.y += 8
	room := max(1, int((reportFoot-34-s.y)/row))
	listed := sites[:min(room, len(sites))]
	for _, site := range listed {
		s.box(reportRule, reportMargin, s.y, reportWidth, 0.75)
		line := s.y + 16
		if len(site.Outages) > 0 {
			// The mark in the margin is there in black and white as well.
			s.box(reportOrange, reportMargin-10, s.y+5, 4, row-9)
		}
		name := fonts.strong.fit(siteName(site.URL), 11, ends[0]-75)
		s.text(fonts.strong, 11, reportInk, reportMargin, line, name)
		s.link(site.URL, reportMargin, s.y+3, fonts.strong.width(name, 11), row-6)
		downtime := "–"
		if len(site.Outages) > 0 {
			downtime = language.brief(site.downtime())
		}
		values := []string{language.uptime(site.stats()), language.number(len(site.Outages)), downtime, language.answerOf(site)}
		for index, end := range ends {
			s.textRight(fonts.text, 11, reportInk, reportMargin+end, line, values[index])
		}
		s.y += row
	}
	s.box(reportRule, reportMargin, s.y, reportWidth, 0.75)
	return sites[len(listed):]
}
