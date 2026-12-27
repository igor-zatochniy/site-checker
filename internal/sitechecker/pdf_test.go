package sitechecker

import (
	"bytes"
	"compress/zlib"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	pdfStream = regexp.MustCompile(`(?s)/Length (\d+)>>\nstream\n`)
	pdfWord   = regexp.MustCompile(`/F(\d) [\d.]+ Tf [\d.-]+ ([\d.-]+) Td <([0-9A-F]*)> Tj`)
)

// textOfPDF reads the lines of a page back from its glyphs.
func textOfPDF(t *testing.T, file []byte) string {
	t.Helper()
	fonts := reportFonts()
	letters := make(map[string]map[uint16]rune)
	for _, font := range []*pdfFont{fonts.title, fonts.text, fonts.strong} {
		letters[font.name] = make(map[uint16]rune)
		for letter, glyph := range font.glyphs {
			letters[font.name][glyph] = letter
		}
	}
	// The fonts are numbered in the order of their descriptors.
	names := regexp.MustCompile(`/FontDescriptor /FontName /(\S+)`).FindAllSubmatch(file, -1)
	var lines []string
	for _, at := range pdfStream.FindAllSubmatchIndex(file, -1) {
		size, _ := strconv.Atoi(string(file[at[2]:at[3]]))
		packed, err := zlib.NewReader(bytes.NewReader(file[at[1] : at[1]+size]))
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(packed)
		if err != nil {
			t.Fatal(err)
		}
		for _, found := range pdfWord.FindAllSubmatch(content, -1) {
			number, _ := strconv.Atoi(string(found[1]))
			glyphs, err := hex.DecodeString(string(found[3]))
			if err != nil {
				t.Fatal(err)
			}
			if y, _ := strconv.ParseFloat(string(found[2]), 64); y < 20 || y > pdfPageHeight-20 {
				t.Errorf("a line stands at %v, outside the page", y)
			}
			line := ""
			for index := 0; index < len(glyphs); index += 2 {
				glyph := uint16(glyphs[index])<<8 | uint16(glyphs[index+1])
				if glyph == 0 {
					t.Error("the page has a letter that the font cannot draw")
				}
				line += string(letters[string(names[number][1])][glyph])
			}
			lines = append(lines, strings.ReplaceAll(line, "\u00a0", " "))
		}
	}
	return strings.Join(lines, "\n")
}

func checkPDF(t *testing.T, file []byte) {
	t.Helper()
	tail := regexp.MustCompile(`startxref\n(\d+)\n%%EOF\n$`).FindSubmatch(file)
	if !bytes.HasPrefix(file, []byte("%PDF-1.7\n")) || tail == nil {
		t.Fatal("the file has no beginning or no end")
	}
	start, _ := strconv.Atoi(string(tail[1]))
	table := regexp.MustCompile(`^xref\n0 (\d+)\n0000000000 65535 f \n((?:\d{10} 00000 n \n)+)trailer`).FindSubmatch(file[start:])
	if table == nil {
		t.Fatal("the table of objects is not where the file says")
	}
	places := strings.Fields(strings.ReplaceAll(string(table[2]), " 00000 n ", ""))
	if count, _ := strconv.Atoi(string(table[1])); count != len(places)+1 {
		t.Fatalf("the table has %d objects, want %d", len(places), count-1)
	}
	for index, place := range places {
		at, _ := strconv.Atoi(place)
		if want := strconv.Itoa(index+1) + " 0 obj\n"; !bytes.HasPrefix(file[at:], []byte(want)) {
			t.Fatalf("object %d is not at %d", index+1, at)
		}
	}
}

func TestPDFPage(t *testing.T) {
	picture := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	picture.Set(1, 1, color.NRGBA{R: 255, A: 128})
	page := &pdfPage{}
	page.text(reportFonts().title, 20, reportInk, 40, 60, "Їжак і Größe")
	page.text(reportFonts().text, 12, reportInk, 40, 90, "44\u202f640")
	page.roundBox(reportBlue, 40, 100, 50, 20, 4)
	page.picture(picture, 40, 130, 30, 20)
	page.link("https://example.com/a(b)\n?q=ї", 40, 100, 50, 20)
	draw := func() []byte {
		return pdfDocument([]*pdfPage{page}, "Звіт (1)", "Їжак", "uk", time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC))
	}
	file := draw()
	checkPDF(t, file)
	if text := textOfPDF(t, file); text != "Їжак і Größe\n44 640" {
		t.Fatalf("text = %q", text)
	}
	for _, want := range []string{"/URI (https://example.com/a%28b%29%0A?q=%D1%97)", "/SMask", "/Lang (uk)", "(D:20261231220000Z)", "/Title <FEFF0417043204560442002000280031"} {
		if !bytes.Contains(file, []byte(want)) {
			t.Errorf("the file does not have %s", want)
		}
	}
	if !bytes.Equal(file, draw()) {
		t.Error("the same page gives another file")
	}
}

func TestReportFontsKnowEveryWord(t *testing.T) {
	fonts := reportFonts()
	texts := []string{"0123456789%–…«»,.:?&@№€'’\"()/+"}
	var collect func(value reflect.Value)
	collect = func(value reflect.Value) {
		switch value.Kind() {
		case reflect.String:
			texts = append(texts, value.String(), strings.ToUpper(value.String()))
		case reflect.Pointer:
			collect(value.Elem())
		case reflect.Struct:
			for index := range value.NumField() {
				collect(value.Field(index))
			}
		case reflect.Array:
			for index := range value.Len() {
				collect(value.Index(index))
			}
		case reflect.Map:
			for _, key := range value.MapKeys() {
				collect(value.MapIndex(key))
			}
		default:
		}
	}
	for _, language := range clientLanguages {
		if language.report() == nil {
			t.Fatalf("no report in %s", language.Name)
		}
		collect(reflect.ValueOf(language))
		collect(reflect.ValueOf(language.report()))
	}
	for _, font := range []*pdfFont{fonts.title, fonts.text, fonts.strong} {
		if missing := font.missing(strings.Join(texts, "")); missing != "" {
			t.Errorf("%s cannot draw %q", font.name, missing)
		}
	}
	if missing := fonts.title.missing("Чай 茶 ☕ 茶"); missing != "茶☕" {
		t.Errorf("missing = %q", missing)
	}
	for _, words := range wordsOfReports {
		for _, reason := range failureReasons {
			if words.reasons[reason.text] == "" {
				t.Errorf("%s has no words for %q", words.title, reason.text)
			}
		}
	}
}

func TestDamagedFont(t *testing.T) {
	content := reportFonts().text.content
	for _, size := range []int{0, 5, 100, 500, 2000} {
		if _, err := readPDFFont("x", content[:size]); !errors.Is(err, errUnusableFont) {
			t.Errorf("%d bytes of a font: error = %v", size, err)
		}
	}
}

func TestLinesFitTheirPlace(t *testing.T) {
	font := reportFonts().text
	text := "Перевірки працювали 80% часу, а сайт відповідав повільно."
	lines := font.wrap(text, 12, 130)
	if len(lines) < 3 || strings.Join(lines, " ") != text {
		t.Fatalf("lines = %q", lines)
	}
	for _, line := range append(lines, font.fit(strings.Repeat("дуже-", 50), 12, 130), font.wrap(strings.Repeat("дуже-", 50), 12, 130)[0]) {
		if width := font.width(line, 12); width > 130 {
			t.Errorf("%q is %v wide", line, width)
		}
	}
	if fitted := font.fit("shop.test", 12, 130); fitted != "shop.test" {
		t.Errorf("fitted = %q", fitted)
	}
}
