package sitechecker

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"image"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// A small writer of PDF files: pages with text in the fonts of the reports,
// boxes, and pictures. The top of the page is 0, and all sizes are points.

const (
	pdfPageWidth  = 595.28
	pdfPageHeight = 841.89
)

type pdfColor [3]uint8

type pdfPage struct {
	drawing bytes.Buffer
	fonts   []*pdfFont
	used    map[*pdfFont]map[uint16]rune
	images  []image.Image
	links   []pdfLink
}

type pdfLink struct {
	box     [4]float64
	address string
}

// pdfNumber writes no more digits than a printer can show.
func pdfNumber(value float64) string {
	text := strconv.FormatFloat(value, 'f', 2, 64)
	return strings.TrimSuffix(strings.TrimRight(text, "0"), ".")
}

func (p *pdfPage) operator(name string, values ...float64) {
	for _, value := range values {
		p.drawing.WriteString(pdfNumber(value))
		p.drawing.WriteByte(' ')
	}
	p.drawing.WriteString(name)
	p.drawing.WriteByte('\n')
}

func (p *pdfPage) fill(color pdfColor) {
	p.operator("rg", float64(color[0])/255, float64(color[1])/255, float64(color[2])/255)
}

// text writes one line. The y is the line on which the letters stand. It
// returns where the line ends.
func (p *pdfPage) text(font *pdfFont, size float64, color pdfColor, x, y float64, text string) float64 {
	number := slices.Index(p.fonts, font)
	if number < 0 {
		number = len(p.fonts)
		p.fonts = append(p.fonts, font)
	}
	if p.used == nil {
		p.used = make(map[*pdfFont]map[uint16]rune)
	}
	if p.used[font] == nil {
		p.used[font] = make(map[uint16]rune)
	}
	p.fill(color)
	fmt.Fprintf(&p.drawing, "BT /F%d %s Tf %s %s Td <", number, pdfNumber(size), pdfNumber(x), pdfNumber(pdfPageHeight-y))
	for _, letter := range drawable.Replace(text) {
		glyph := font.glyphs[letter]
		if _, known := p.used[font][glyph]; !known {
			p.used[font][glyph] = letter
		}
		fmt.Fprintf(&p.drawing, "%04X", glyph)
	}
	p.drawing.WriteString("> Tj ET\n")
	return x + font.width(text, size)
}

func (p *pdfPage) textRight(font *pdfFont, size float64, color pdfColor, right, y float64, text string) {
	p.text(font, size, color, right-font.width(text, size), y, text)
}

func (p *pdfPage) box(color pdfColor, x, y, width, height float64) {
	p.fill(color)
	p.operator("re", x, pdfPageHeight-y-height, width, height)
	p.operator("f")
}

// roundBox draws its corners with curves that come close to a quarter circle.
func (p *pdfPage) roundBox(color pdfColor, x, y, width, height, radius float64) {
	const bend = 0.4477 // how far the handles of the curve stay from the corner
	left, right, top, bottom := x, x+width, pdfPageHeight-y, pdfPageHeight-y-height
	near := radius * bend
	p.fill(color)
	p.operator("m", left+radius, bottom)
	p.operator("l", right-radius, bottom)
	p.operator("c", right-near, bottom, right, bottom+near, right, bottom+radius)
	p.operator("l", right, top-radius)
	p.operator("c", right, top-near, right-near, top, right-radius, top)
	p.operator("l", left+radius, top)
	p.operator("c", left+near, top, left, top-near, left, top-radius)
	p.operator("l", left, bottom+radius)
	p.operator("c", left, bottom+near, left+near, bottom, left+radius, bottom)
	p.operator("f")
}

func (p *pdfPage) picture(picture image.Image, x, y, width, height float64) {
	p.images = append(p.images, picture)
	p.operator("q")
	p.operator("cm", width, 0, 0, height, x, pdfPageHeight-y-height)
	fmt.Fprintf(&p.drawing, "/I%d Do\n", len(p.images)-1)
	p.operator("Q")
}

func (p *pdfPage) link(address string, x, y, width, height float64) {
	p.links = append(p.links, pdfLink{box: [4]float64{x, pdfPageHeight - y - height, x + width, pdfPageHeight - y}, address: address})
}

// pdfFile collects the numbered objects of the file.
type pdfFile struct {
	content bytes.Buffer
	starts  []int
}

// reserve gives an object its number before it is written.
func (f *pdfFile) reserve() int {
	f.starts = append(f.starts, 0)
	return len(f.starts)
}

func (f *pdfFile) write(number int, body string) {
	f.starts[number-1] = f.content.Len()
	fmt.Fprintf(&f.content, "%d 0 obj\n%s\nendobj\n", number, body)
}

func (f *pdfFile) add(body string) int {
	number := f.reserve()
	f.write(number, body)
	return number
}

// addStream packs the content. The attributes describe it.
func (f *pdfFile) addStream(attributes string, content []byte) int {
	var packed bytes.Buffer
	packer := zlib.NewWriter(&packed)
	_, _ = packer.Write(content) // A buffer in memory takes everything.
	_ = packer.Close()
	return f.add(fmt.Sprintf("<<%s /Filter /FlateDecode /Length %d>>\nstream\n%s\nendstream", attributes, packed.Len(), packed.Bytes()))
}

// pdfText is a text for the reader of the file and not for its page.
func pdfText(text string) string {
	var encoded strings.Builder
	encoded.WriteString("<FEFF")
	for _, unit := range utf16.Encode([]rune(text)) {
		fmt.Fprintf(&encoded, "%04X", unit)
	}
	encoded.WriteByte('>')
	return encoded.String()
}

// pdfAddress keeps an address from ending the string that holds it.
func pdfAddress(address string) string {
	var safe strings.Builder
	for _, letter := range []byte(address) {
		if letter <= ' ' || letter > '~' || strings.IndexByte(`()\<>`, letter) >= 0 {
			fmt.Fprintf(&safe, "%%%02X", letter)
			continue
		}
		safe.WriteByte(letter)
	}
	return "(" + safe.String() + ")"
}

func (f *pdfFile) addFont(font *pdfFont, used map[uint16]rune) int {
	file := f.addStream(fmt.Sprintf(" /Length1 %d", len(font.content)), font.content)
	descriptor := f.add(fmt.Sprintf("<</Type /FontDescriptor /FontName /%s /Flags 4 /FontBBox [%d %d %d %d] /ItalicAngle 0 /Ascent %d /Descent %d /CapHeight %d /StemV 80 /FontFile2 %d 0 R>>",
		font.name, font.box[0], font.box[1], font.box[2], font.box[3], font.ascent, font.descent, font.capHeight, file))
	var widths, letters strings.Builder
	glyphs := slices.Sorted(maps.Keys(used))
	for _, glyph := range glyphs {
		fmt.Fprintf(&widths, "%d [%d] ", glyph, font.widths[glyph])
	}
	letterFont := f.add(fmt.Sprintf("<</Type /Font /Subtype /CIDFontType2 /BaseFont /%s /CIDSystemInfo <</Registry (Adobe) /Ordering (Identity) /Supplement 0>> /FontDescriptor %d 0 R /DW 500 /W [%s] /CIDToGIDMap /Identity>>",
		font.name, descriptor, strings.TrimSpace(widths.String())))
	// Without this table a person could not search or copy the text.
	for part := range slices.Chunk(glyphs, 100) {
		fmt.Fprintf(&letters, "%d beginbfchar\n", len(part))
		for _, glyph := range part {
			fmt.Fprintf(&letters, "<%04X> <%04X>\n", glyph, utf16.Encode([]rune{used[glyph]})[0])
		}
		letters.WriteString("endbfchar\n")
	}
	names := f.addStream("", []byte("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n"+
		"/CIDSystemInfo <</Registry (Adobe) /Ordering (UCS) /Supplement 0>> def\n/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n"+
		"1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n"+letters.String()+
		"endcmap\nCMapName currentdict /CMap defineresource pop\nend\nend"))
	return f.add(fmt.Sprintf("<</Type /Font /Subtype /Type0 /BaseFont /%s /Encoding /Identity-H /DescendantFonts [%d 0 R] /ToUnicode %d 0 R>>", font.name, letterFont, names))
}

func (f *pdfFile) addImage(picture image.Image) int {
	bounds := picture.Bounds()
	colors := make([]byte, 0, bounds.Dx()*bounds.Dy()*3)
	covers := make([]byte, 0, bounds.Dx()*bounds.Dy())
	solid := true
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			red, green, blue, cover := picture.At(x, y).RGBA()
			if cover != 0 {
				// The picture comes with its colors already mixed with the cover.
				red, green, blue = red*0xffff/cover, green*0xffff/cover, blue*0xffff/cover
			}
			colors = append(colors, byte(red>>8), byte(green>>8), byte(blue>>8)) // #nosec G115 -- the upper half of 16 bits.
			covers = append(covers, byte(cover>>8))                              // #nosec G115 -- the upper half of 16 bits.
			solid = solid && cover == 0xffff
		}
	}
	size := fmt.Sprintf(" /Type /XObject /Subtype /Image /Width %d /Height %d /BitsPerComponent 8", bounds.Dx(), bounds.Dy())
	mask := ""
	if !solid {
		mask = fmt.Sprintf(" /SMask %d 0 R", f.addStream(size+" /ColorSpace /DeviceGray", covers))
	}
	return f.addStream(size+" /ColorSpace /DeviceRGB"+mask, colors)
}

// pdfDocument puts pages into a file. The same pages give the same file.
func pdfDocument(pages []*pdfPage, title, author, language string, madeAt time.Time) []byte {
	file := &pdfFile{}
	file.content.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	catalog, list := file.reserve(), file.reserve()

	// Every font and picture is in the file once, with the letters of all pages.
	used := make(map[*pdfFont]map[uint16]rune)
	for _, page := range pages {
		for _, font := range page.fonts {
			if used[font] == nil {
				used[font] = make(map[uint16]rune)
			}
			maps.Copy(used[font], page.used[font])
		}
	}
	fonts, images := make(map[*pdfFont]int), make(map[image.Image]int)
	var sheets strings.Builder
	for _, page := range pages {
		var pageFonts, pageImages, links strings.Builder
		for index, font := range page.fonts {
			if fonts[font] == 0 {
				fonts[font] = file.addFont(font, used[font])
			}
			fmt.Fprintf(&pageFonts, "/F%d %d 0 R ", index, fonts[font])
		}
		for index, picture := range page.images {
			if images[picture] == 0 {
				images[picture] = file.addImage(picture)
			}
			fmt.Fprintf(&pageImages, "/I%d %d 0 R ", index, images[picture])
		}
		for _, link := range page.links {
			fmt.Fprintf(&links, "%d 0 R ", file.add(fmt.Sprintf("<</Type /Annot /Subtype /Link /Rect [%s %s %s %s] /Border [0 0 0] /F 4 /A <</Type /Action /S /URI /URI %s>>>>",
				pdfNumber(link.box[0]), pdfNumber(link.box[1]), pdfNumber(link.box[2]), pdfNumber(link.box[3]), pdfAddress(link.address))))
		}
		drawing := file.addStream("", page.drawing.Bytes())
		fmt.Fprintf(&sheets, "%d 0 R ", file.add(fmt.Sprintf("<</Type /Page /Parent %d 0 R /MediaBox [0 0 %s %s] /Resources <</Font <<%s>> /XObject <<%s>>>> /Annots [%s] /Contents %d 0 R>>",
			list, pdfNumber(pdfPageWidth), pdfNumber(pdfPageHeight), pageFonts.String(), pageImages.String(), strings.TrimSpace(links.String()), drawing)))
	}
	file.write(list, fmt.Sprintf("<</Type /Pages /Kids [%s] /Count %d>>", strings.TrimSpace(sheets.String()), len(pages)))
	file.write(catalog, fmt.Sprintf("<</Type /Catalog /Pages %d 0 R /Lang (%s) /ViewerPreferences <</DisplayDocTitle true>>>>", list, language))
	about := "<</Title " + pdfText(title) + " /Producer (Site Checker) /CreationDate (D:" + madeAt.UTC().Format("20060102150405") + "Z)"
	if author != "" {
		about += " /Author " + pdfText(author)
	}
	info := file.add(about + ">>")

	table := file.content.Len()
	fmt.Fprintf(&file.content, "xref\n0 %d\n0000000000 65535 f \n", len(file.starts)+1)
	for _, start := range file.starts {
		fmt.Fprintf(&file.content, "%010d 00000 n \n", start)
	}
	fmt.Fprintf(&file.content, "trailer\n<</Size %d /Root %d 0 R /Info %d 0 R>>\nstartxref\n%d\n%%%%EOF\n", len(file.starts)+1, catalog, info, table)
	return file.content.Bytes()
}
