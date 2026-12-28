package sitechecker

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
)

// The banners repeat the first screen of the panel: its fonts, its colours,
// and a word that says how things are. The checks are drawn under the word.
//
//go:embed telegram
var telegramPictures embed.FS

type telegramBanner string

const (
	telegramBannerConnected telegramBanner = "connected"
	telegramBannerDown      telegramBanner = "down"
	telegramBannerStillDown telegramBanner = "still-down"
	telegramBannerUp        telegramBanner = "up"
	telegramBannerAllUp     telegramBanner = "all-up"
	telegramBannerFailing   telegramBanner = "failing"

	telegramBarCount  = 48
	telegramBarWidth  = 19
	telegramBarGap    = 6
	telegramBarsLeft  = 43
	telegramBarsTop   = 200
	telegramBarsEmpty = 6
)

type telegramBarColors struct{ good, bad color.Color }

var (
	colorInk = color.RGBA{0x10, 0x13, 0x2b, 0xff}

	telegramBarsOnBlue   = telegramBarColors{good: color.RGBA{0xae, 0xb8, 0xff, 0xff}, bad: color.RGBA{0xff, 0x6b, 0x2c, 0xff}}
	telegramBarsOnOrange = telegramBarColors{good: color.RGBA{0xff, 0xd3, 0xbf, 0xff}, bad: colorInk}

	// The welcome picture has its own bars, because there may be no checks yet.
	telegramBannerBars = map[telegramBanner]telegramBarColors{
		telegramBannerDown:      telegramBarsOnOrange,
		telegramBannerStillDown: telegramBarsOnOrange,
		telegramBannerUp:        telegramBarsOnBlue,
		telegramBannerAllUp:     telegramBarsOnBlue,
		telegramBannerFailing:   {good: color.RGBA{0xff, 0x9d, 0x72, 0xff}, bad: colorInk},
	}
)

// file is the picture with the number of sites, such as "5 down". From ten
// sites on, the words under the picture have to say it.
func (b telegramBanner) file(language string, count int) string {
	folder := "telegram/"
	if language != "" && language != botLanguages[0].Code {
		folder += language + "/"
	}
	if count > 1 && count < 10 {
		return fmt.Sprintf("%s%s-%d.png", folder, b, count)
	}
	return folder + string(b) + ".png"
}

// draw adds one bar for each check, as the panel does: a slow answer is a
// higher bar, and a failure reaches the top.
func (b telegramBanner) draw(language string, count int, checks []CheckPoint) ([]byte, error) {
	content, err := telegramPictures.ReadFile(b.file(language, count))
	if err != nil {
		return nil, fmt.Errorf("read banner: %w", err)
	}
	colors, hasBars := telegramBannerBars[b]
	if !hasBars {
		return content, nil
	}
	decoded, err := png.Decode(bytes.NewReader(content))
	if err != nil {
		return nil, fmt.Errorf("decode banner: %w", err)
	}
	banner, ok := decoded.(*image.Paletted)
	if !ok || len(banner.Palette) > 254 {
		return nil, errors.New("banner has no room for the colours of the bars")
	}
	good := uint8(len(banner.Palette))
	bad := good + 1
	banner.Palette = append(banner.Palette, colors.good, colors.bad)

	checks = checks[max(0, len(checks)-telegramBarCount):]
	slowest := int64(1)
	for _, check := range checks {
		if check.Success {
			slowest = max(slowest, check.LatencyMS)
		}
	}
	missing := telegramBarCount - len(checks)
	for index := range telegramBarCount {
		height, paint := telegramBarsEmpty, good
		if index >= missing {
			check := checks[index-missing]
			height = telegramBarsTop
			if check.Success {
				height = max(telegramBarsTop*16/100, int(int64(telegramBarsTop*62/100)*check.LatencyMS/slowest))
			} else {
				paint = bad
			}
		}
		left := telegramBarsLeft + index*(telegramBarWidth+telegramBarGap)
		for y := banner.Rect.Max.Y - height; y < banner.Rect.Max.Y; y++ {
			for x := left; x < left+telegramBarWidth; x++ {
				banner.SetColorIndex(x, y, paint)
			}
		}
	}

	var picture bytes.Buffer
	if err := png.Encode(&picture, banner); err != nil {
		return nil, fmt.Errorf("encode picture: %w", err)
	}
	return picture.Bytes(), nil
}
