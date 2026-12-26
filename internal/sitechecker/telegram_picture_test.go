package sitechecker

import (
	"bytes"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestTelegramBannerShowsChecks(t *testing.T) {
	checks := []CheckPoint{{Success: true, LatencyMS: 100}, {Success: true, LatencyMS: 400}, {Success: false}}
	for banner, colors := range telegramBannerBars {
		content, err := banner.draw(checks)
		if err != nil {
			t.Fatalf("%s: %v", banner, err)
		}
		if len(content) > 100*1024 {
			t.Errorf("%s takes %d bytes, too many for a phone at night", banner, len(content))
		}
		picture, err := png.Decode(bytes.NewReader(content))
		if err != nil {
			t.Fatalf("%s: %v", banner, err)
		}
		bottom := picture.Bounds().Max.Y
		// Bars from the right: the failure, the slowest answer, a fast one, and
		// then a line for the checks that did not happen yet.
		for bar, want := range []struct {
			height int
			paint  color.Color
		}{{telegramBarsTop, colors.bad}, {124, colors.good}, {32, colors.good}, {telegramBarsEmpty, colors.good}} {
			x := telegramBarsLeft + (telegramBarCount-1-bar)*(telegramBarWidth+telegramBarGap)
			if got := picture.At(x, bottom-want.height); !sameColor(got, want.paint) {
				t.Errorf("%s, bar %d: colour at its top = %v, want %v", banner, bar, got, want.paint)
			}
			if above := picture.At(x, bottom-want.height-1); sameColor(above, want.paint) {
				t.Errorf("%s, bar %d is higher than %d", banner, bar, want.height)
			}
		}
		if edge := picture.At(telegramBarsLeft+telegramBarCount*(telegramBarWidth+telegramBarGap)-telegramBarGap, bottom-1); sameColor(edge, colors.bad) {
			t.Errorf("%s: the last bar is too wide", banner)
		}
	}
}

func TestTelegramBannerWithoutChecks(t *testing.T) {
	for _, banner := range []telegramBanner{telegramBannerConnected, telegramBannerUp} {
		if content, err := banner.draw(nil); err != nil || len(content) == 0 {
			t.Errorf("%s: %d bytes, error = %v", banner, len(content), err)
		}
	}
	if _, err := telegramBanner("missing").draw(nil); err == nil {
		t.Error("a missing banner has no error")
	}
}

func TestTelegramAvatarSuitsTelegram(t *testing.T) {
	content, err := telegramPictures.ReadFile("telegram/avatar.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if avatar, err := jpeg.DecodeConfig(bytes.NewReader(content)); err != nil || avatar.Width != 640 || avatar.Height != 640 {
		t.Fatalf("avatar = %dx%d, error = %v", avatar.Width, avatar.Height, err)
	}
}

func sameColor(a, b color.Color) bool {
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	return ar == br && ag == bg && ab == bb
}
