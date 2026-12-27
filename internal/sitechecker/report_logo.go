package sitechecker

import (
	"image"
	"image/color"
	"math"
)

// shrunk makes a picture fit into a box. Each new pixel is the average of the
// old ones that it covers, so thin letters in a logo stay readable.
func shrunk(picture image.Image, bounds image.Rectangle, width, height int) image.Image {
	scale := min(1, float64(width)/float64(bounds.Dx()), float64(height)/float64(bounds.Dy()))
	small := image.NewNRGBA(image.Rect(0, 0, max(1, int(math.Round(float64(bounds.Dx())*scale))), max(1, int(math.Round(float64(bounds.Dy())*scale)))))
	stepX, stepY := float64(bounds.Dx())/float64(small.Rect.Dx()), float64(bounds.Dy())/float64(small.Rect.Dy())
	for y := range small.Rect.Dy() {
		top, bottom := covered(y, stepY, bounds.Dy())
		for x := range small.Rect.Dx() {
			left, right := covered(x, stepX, bounds.Dx())
			var red, green, blue, cover, count uint64
			for fromY := top; fromY < bottom; fromY++ {
				for fromX := left; fromX < right; fromX++ {
					r, g, b, a := picture.At(bounds.Min.X+fromX, bounds.Min.Y+fromY).RGBA()
					red, green, blue, cover, count = red+uint64(r), green+uint64(g), blue+uint64(b), cover+uint64(a), count+1
				}
			}
			mixed := color.RGBA64{R: uint16(red / count), G: uint16(green / count), B: uint16(blue / count), A: uint16(cover / count)} // #nosec G115 -- an average of 16 bits has 16 bits.
			small.Set(x, y, mixed)
		}
	}
	return small
}

// covered are the old pixels under a new one, at least one of them.
func covered(index int, step float64, limit int) (from, to int) {
	from = min(limit-1, int(float64(index)*step))
	to = min(limit, int(math.Ceil(float64(index+1)*step-1e-9)))
	return from, max(from+1, to)
}

// inkBounds leaves out the edges that nobody sees on white paper: they would
// make the logo smaller. Nothing is left of a white logo.
func inkBounds(picture image.Image) image.Rectangle {
	const faint = 0x0800
	bounds := picture.Bounds()
	ink := image.Rectangle{Min: bounds.Max, Max: bounds.Min}
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, a := picture.At(x, y).RGBA()
			// What the paper adds under a pixel that lets some light through.
			paper := 0xffff - a
			if r+paper > 0xffff-faint && g+paper > 0xffff-faint && b+paper > 0xffff-faint {
				continue
			}
			ink.Min.X, ink.Min.Y = min(ink.Min.X, x), min(ink.Min.Y, y)
			ink.Max.X, ink.Max.Y = max(ink.Max.X, x+1), max(ink.Max.Y, y+1)
		}
	}
	return ink
}
