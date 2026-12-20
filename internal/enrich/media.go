package enrich

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	_ "image/png" // WhatsApp images are JPEG; screenshots sometimes PNG
)

// shrink re-encodes a photo as JPEG with its long side at most max pixels:
// vision tokens grow with resolution, and the free tier counts every one.
// Images it can't decode (e.g. WebP) are passed through unchanged.
func shrink(b []byte, max int) ([]byte, error) {
	src, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return b, nil
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if w <= max && h <= max {
		if bytes.HasPrefix(b, []byte{0xFF, 0xD8}) { // already a small JPEG
			return b, nil
		}
	} else if w >= h {
		w, h = max, h*max/w
	} else {
		w, h = w*max/h, max
	}
	// ponytail: nearest-neighbour scaling; plenty for a model reading a photo.
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	sb := src.Bounds()
	for y := 0; y < h; y++ {
		sy := sb.Min.Y + y*sb.Dy()/h
		for x := 0; x < w; x++ {
			dst.Set(x, y, src.At(sb.Min.X+x*sb.Dx()/w, sy))
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 80}); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func dataURL(b []byte) string {
	mime := "image/jpeg"
	if bytes.HasPrefix(b, []byte("\x89PNG")) {
		mime = "image/png"
	} else if len(b) > 12 && string(b[8:12]) == "WEBP" {
		mime = "image/webp"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(b)
}
