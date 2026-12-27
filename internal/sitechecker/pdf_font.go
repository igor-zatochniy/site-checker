package sitechecker

import (
	"embed"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// A PDF carries its own letters, so that a report in Ukrainian looks the same
// on every computer. The files are made of the fonts of the panel.
//
//go:embed report_fonts
var reportFontFiles embed.FS

// pdfFont is a TrueType font with just as much detail as a PDF needs.
type pdfFont struct {
	name    string
	content []byte
	// All sizes are in thousandths of the size of the text, as in a PDF.
	ascent, descent, capHeight int
	box                        [4]int
	glyphs                     map[rune]uint16
	widths                     []int
}

var errUnusableFont = errors.New("the font cannot be read")

type pdfFonts struct {
	title, text, strong *pdfFont
}

var reportFonts = sync.OnceValue(func() pdfFonts {
	load := func(file, name string) *pdfFont {
		content, err := reportFontFiles.ReadFile("report_fonts/" + file)
		if err != nil {
			panic(err)
		}
		font, err := readPDFFont(name, content)
		if err != nil {
			// The files are a part of the program, and a test reads them.
			panic(fmt.Errorf("%s: %w", file, err))
		}
		return font
	}
	return pdfFonts{
		title:  load("geologica-semibold.ttf", "Geologica-SemiBold"),
		text:   load("onest-regular.ttf", "Onest-Regular"),
		strong: load("onest-medium.ttf", "Onest-Medium"),
	}
})

// readPDFFont reads the tables that say how wide each letter is.
func readPDFFont(name string, content []byte) (font *pdfFont, err error) {
	defer func() {
		// A read behind the end of the file means that the file is damaged.
		if recover() != nil {
			font, err = nil, errUnusableFont
		}
	}()
	u16 := func(at int) int { return int(binary.BigEndian.Uint16(content[at:])) }
	i16 := func(at int) int { return int(int16(binary.BigEndian.Uint16(content[at:]))) } // #nosec G115 -- the font stores signed numbers this way.
	u32 := func(at int) int { return int(binary.BigEndian.Uint32(content[at:])) }

	tables := make(map[string]int)
	for index := range u16(4) {
		entry := 12 + index*16
		tables[string(content[entry:entry+4])] = u32(entry + 8)
	}
	for _, needed := range []string{"head", "hhea", "hmtx", "maxp", "cmap", "OS/2"} {
		if tables[needed] == 0 {
			return nil, errUnusableFont
		}
	}
	units := u16(tables["head"] + 18)
	if units == 0 {
		return nil, errUnusableFont
	}
	scaled := func(value int) int { return value * 1000 / units }

	font = &pdfFont{
		name: name, content: content, glyphs: make(map[rune]uint16),
		ascent: scaled(i16(tables["hhea"] + 4)), descent: scaled(i16(tables["hhea"] + 6)),
		capHeight: scaled(i16(tables["OS/2"] + 88)),
	}
	for index := range font.box {
		font.box[index] = scaled(i16(tables["head"] + 36 + index*2))
	}
	count, measured := u16(tables["maxp"]+4), u16(tables["hhea"]+34)
	font.widths = make([]int, count)
	for glyph := range count {
		font.widths[glyph] = scaled(u16(tables["hmtx"] + min(glyph, measured-1)*4))
	}
	for index := range u16(tables["cmap"] + 2) {
		start := tables["cmap"] + u32(tables["cmap"]+4+index*8+4)
		if u16(start) != 4 {
			continue
		}
		segments := u16(start+6) / 2
		ends := start + 14
		starts := ends + segments*2 + 2
		deltas, offsets := starts+segments*2, starts+segments*4
		for segment := range segments {
			first, last := u16(starts+segment*2), u16(ends+segment*2)
			offset := u16(offsets + segment*2)
			for code := first; code <= last && code != 0xffff; code++ {
				glyph := code
				if offset != 0 {
					if glyph = u16(offsets + segment*2 + offset + (code-first)*2); glyph == 0 {
						continue
					}
				}
				if glyph = (glyph + u16(deltas+segment*2)) & 0xffff; glyph != 0 && glyph < count {
					font.glyphs[rune(code)] = uint16(glyph) // #nosec G115 -- the line above keeps 16 bits.
				}
			}
		}
	}
	if len(font.glyphs) == 0 {
		return nil, errUnusableFont
	}
	return font, nil
}

// drawable replaces the few signs that the fonts do not have but texts do.
var drawable = strings.NewReplacer("\u202f", "\u00a0", "\u2009", "\u00a0", "\u2011", "-", "\u00ad", "", "\t", " ")

// missing returns the letters of a text that the font cannot draw.
func (f *pdfFont) missing(text string) string {
	var missing strings.Builder
	for _, letter := range drawable.Replace(text) {
		if _, known := f.glyphs[letter]; !known && !strings.ContainsRune(missing.String(), letter) {
			missing.WriteRune(letter)
		}
	}
	return missing.String()
}

// width measures a line of text in points.
func (f *pdfFont) width(text string, size float64) float64 {
	total := 0
	for _, letter := range drawable.Replace(text) {
		total += f.widths[f.glyphs[letter]]
	}
	return float64(total) * size / 1000
}

// fit cuts a text that is wider than its place.
func (f *pdfFont) fit(text string, size, width float64) string {
	if f.width(text, size) <= width {
		return text
	}
	letters := []rune(text)
	for len(letters) > 1 && f.width(string(letters)+"…", size) > width {
		letters = letters[:len(letters)-1]
	}
	return strings.TrimRight(string(letters), " .,") + "…"
}

// wrap breaks a text into lines between its words.
func (f *pdfFont) wrap(text string, size, width float64) []string {
	var lines []string
	line := ""
	for _, word := range strings.Split(text, " ") {
		if longer := strings.TrimPrefix(line+" "+word, " "); line == "" || f.width(longer, size) <= width {
			line = longer
			continue
		}
		lines = append(lines, line)
		line = word
	}
	lines = append(lines, line)
	for index := range lines {
		lines[index] = f.fit(lines[index], size, width)
	}
	return lines
}
