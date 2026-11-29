package library

import (
	"bytes"
	"image"
	"image/draw"
	_ "image/gif" // register decoder
	"image/jpeg"
	_ "image/png" // register decoder
	"os"
)

// writeCoverJPEG stores src as a JPEG at dst. JPEG input is copied verbatim;
// PNG/GIF are re-encoded. Formats the standard library cannot decode (e.g.
// WebP) are copied as-is: players sniff the content, and a cover in the wrong
// container is still better than none.
func writeCoverJPEG(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	_, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err == nil && format != "jpeg" {
		if img, _, derr := image.Decode(bytes.NewReader(data)); derr == nil {
			// JPEG has no alpha: flatten transparent covers onto white.
			rgba := image.NewRGBA(img.Bounds())
			draw.Draw(rgba, rgba.Bounds(), image.White, image.Point{}, draw.Src)
			draw.Draw(rgba, rgba.Bounds(), img, img.Bounds().Min, draw.Over)
			var buf bytes.Buffer
			if eerr := jpeg.Encode(&buf, rgba, &jpeg.Options{Quality: 92}); eerr == nil {
				data = buf.Bytes()
			}
		}
	}
	return writeFileAtomic(dst, data)
}
