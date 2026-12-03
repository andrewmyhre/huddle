package server

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"

	_ "image/gif"  // registered for image.Decode and image.DecodeConfig
	_ "image/jpeg" // likewise
	_ "image/png"  // likewise

	_ "golang.org/x/image/webp" // likewise
)

// Image dimensions, read from the header only (IMM-2852). An attachment
// records the size the picture is drawn at, so the thread can reserve its
// box before the bytes arrive. Nothing here decodes a pixel: image.DecodeConfig
// reads the header (PNG IHDR, JPEG SOF, GIF screen descriptor, WebP VP8
// header), so a decompression bomb costs the same as a small file.

func headOf(data []byte) []byte {
	if len(data) > 512 {
		return data[:512]
	}
	return data
}

// imageHeader is the one reading of an image's header, used by the thumbnail
// route and by the attachment's recorded size: its sniffed type (a PNG, JPEG,
// GIF or WebP by its bytes, else ok is false) and the dimensions of its header.
// For a WebP the dimensions are those of every frame header, which must agree
// with the canvas (webpFrames); image.DecodeConfig alone reads only the canvas,
// while Decode allocates from the frame.
func imageHeader(data []byte) (cfg image.Config, mediaType string, ok bool) {
	mediaType = sniffMediaType(headOf(data))
	if !thumbMedia[mediaType] {
		return image.Config{}, mediaType, false
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return image.Config{}, mediaType, false
	}
	if mediaType == "image/webp" {
		w, h, err := webpFrames(data)
		if err != nil || w != cfg.Width || h != cfg.Height {
			return image.Config{}, mediaType, false
		}
	}
	return cfg, mediaType, true
}

// imageDims is the width and height an image is drawn at, from its header:
// the stored size, swapped for a JPEG whose EXIF orientation turns it a
// quarter (what a browser does to the original). ok is false for anything
// that is not a PNG, JPEG, GIF or WebP by its bytes, a header that does not
// read, or a size of zero.
func imageDims(data []byte) (w, h int, ok bool) {
	cfg, _, ok := imageHeader(data)
	if !ok {
		return 0, 0, false
	}
	w, h = cfg.Width, cfg.Height
	if o := jpegOrientation(data); o >= 5 {
		w, h = h, w
	}
	return w, h, true
}

// webpFrames walks the RIFF chunks of a WebP and returns the dimensions of
// its image frames, an error when they disagree with each other or with the
// VP8X canvas, or for an animation or a malformed chunk. The WebP decoder
// takes the canvas size from VP8X but allocates from the VP8 or VP8L frame
// header, so a 1x1 canvas can carry a frame declaring 16383x16383.
func webpFrames(data []byte) (w, h int, err error) {
	bad := errors.New("webp: unsupported or malformed")
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, bad
	}
	canvasW, canvasH, frames := 0, 0, 0
	for i := 12; i+8 <= len(data); {
		kind, n := string(data[i:i+4]), int(binary.LittleEndian.Uint32(data[i+4:i+8]))
		body := data[i+8:]
		if n < 0 || n > len(body) {
			return 0, 0, bad
		}
		body = body[:n]
		switch kind {
		case "VP8X":
			if n < 10 {
				return 0, 0, bad
			}
			canvasW = 1 + (int(body[4]) | int(body[5])<<8 | int(body[6])<<16)
			canvasH = 1 + (int(body[7]) | int(body[8])<<8 | int(body[9])<<16)
		case "ANIM", "ANMF":
			return 0, 0, bad
		case "VP8 ":
			if n < 10 || body[3] != 0x9d || body[4] != 0x01 || body[5] != 0x2a {
				return 0, 0, bad
			}
			fw, fh := int(binary.LittleEndian.Uint16(body[6:8])&0x3fff), int(binary.LittleEndian.Uint16(body[8:10])&0x3fff)
			if frames > 0 && (fw != w || fh != h) {
				return 0, 0, bad
			}
			w, h, frames = fw, fh, frames+1
		case "VP8L":
			if n < 5 || body[0] != 0x2f {
				return 0, 0, bad
			}
			bits := binary.LittleEndian.Uint32(body[1:5])
			fw, fh := int(bits&0x3fff)+1, int(bits>>14&0x3fff)+1
			if frames > 0 && (fw != w || fh != h) {
				return 0, 0, bad
			}
			w, h, frames = fw, fh, frames+1
		}
		i += 8 + n + n&1
	}
	if frames != 1 || w <= 0 || h <= 0 || (canvasW != 0 && (canvasW != w || canvasH != h)) {
		return 0, 0, bad
	}
	return w, h, nil
}

// jpegOrientation is the EXIF orientation (1 to 8) of a JPEG, 1 when data is
// not a JPEG or says nothing. Only the segments before the image data are read.
func jpegOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xFF {
			return 1
		}
		marker := data[i+1]
		if marker == 0xFF { // fill byte
			i++
			continue
		}
		if marker == 0xDA || marker == 0xD9 { // start of scan, end of image
			return 1
		}
		n := int(binary.BigEndian.Uint16(data[i+2 : i+4]))
		if n < 2 || i+2+n > len(data) {
			return 1
		}
		if marker == 0xE1 {
			if o := exifOrientation(data[i+4 : i+2+n]); o != 0 {
				return o
			}
		}
		i += 2 + n
	}
	return 1
}

// exifOrientation reads tag 0x0112 of IFD0 from an APP1 payload, 0 when it is
// not an Exif block or holds no valid orientation.
func exifOrientation(b []byte) int {
	if len(b) < 14 || string(b[:6]) != "Exif\x00\x00" {
		return 0
	}
	t := b[6:]
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 0
	}
	if bo.Uint16(t[2:4]) != 42 {
		return 0
	}
	off := int(bo.Uint32(t[4:8]))
	if off < 8 || off+2 > len(t) {
		return 0
	}
	count := int(bo.Uint16(t[off : off+2]))
	for k := 0; k < count; k++ {
		e := off + 2 + 12*k
		if e+12 > len(t) {
			return 0
		}
		if bo.Uint16(t[e:e+2]) == 0x0112 && bo.Uint16(t[e+2:e+4]) == 3 {
			if o := int(bo.Uint16(t[e+8 : e+10])); o >= 1 && o <= 8 {
				return o
			}
			return 0
		}
	}
	return 0
}

// orient turns src upright for an EXIF orientation o (1 is as stored).
func orient(src *image.NRGBA, o int) *image.NRGBA {
	if o <= 1 || o > 8 {
		return src
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dw, dh := sw, sh
	if o >= 5 {
		dw, dh = sh, sw
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < sh; y++ {
		for x := 0; x < sw; x++ {
			var nx, ny int
			switch o {
			case 2: // mirrored horizontally
				nx, ny = sw-1-x, y
			case 3: // rotated 180
				nx, ny = sw-1-x, sh-1-y
			case 4: // mirrored vertically
				nx, ny = x, sh-1-y
			case 5: // transposed
				nx, ny = y, x
			case 6: // rotated 90 clockwise to be upright
				nx, ny = sh-1-y, x
			case 7: // transversed
				nx, ny = sh-1-y, sw-1-x
			case 8: // rotated 90 counter-clockwise to be upright
				nx, ny = y, sw-1-x
			}
			dst.SetNRGBA(nx, ny, src.NRGBAAt(b.Min.X+x, b.Min.Y+y))
		}
	}
	return dst
}

// jpegDecodeBytes is what Go's JPEG decoder allocates for data, worked out from
// the marker segments alone (nothing is decoded): the image planes (each
// component at its own sampling, rounded up to whole MCUs), for a progressive
// JPEG the coefficient buffers (64 int32, 256 bytes, per 8x8 block per
// component, allocated up front), and the buffer of the conversion Go makes
// after the scans: a 4-component JPEG is always converted to an image.CMYK
// (4 bytes a pixel, applyBlack) and a 3-component one to an image.RGBA (4 bytes
// a pixel, convertToRGB) when isRGB says it is RGB and not YCbCr. This mirrors
// image/jpeg of Go 1.27.4 (reader.go: decode's tail, applyBlack, isRGB,
// convertToRGB, processApp0Marker and processApp14Marker; scan.go: makeImg);
// those functions are older than 1.27, and production builds with Go 1.26 (go.mod
// and the golang:1.26 images), whose reader.go was not re-read here. Go 1.27
// also relaxed the subsampling ratios it accepts ("flex" mode), which is where a
// future Go would need this re-checked.
//
// isRGB is: no JFIF APP0 (the last APP0 seen decides), and either an Adobe APP14
// with transform 0, or component ids 'R', 'G', 'B'. The segments are walked to
// the end of the file, skipping entropy-coded data, because a later scan's
// APP0 or APP14 changes the answer the same as an earlier one.
//
// ok is false for a JPEG whose frame header is missing or malformed, or whose
// process Go does not decode (arithmetic coding, lossless, hierarchical): the
// thumbnail route refuses those instead of finding out in the decoder.
func jpegDecodeBytes(data []byte) (planes, coef int64, progressive, ok bool) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 0, 0, false, false
	}
	var (
		sof            []byte
		sofMarker      byte
		jfif, adobe    bool
		adobeTransform byte
	)
	// The loop is image/jpeg's decode loop (reader.go, identical in Go 1.26.0 and
	// 1.27.4): read two bytes; while the first is not 0xFF, drop it and read one
	// more (extraneous data); a marker of 0 ("\xff\x00") is extraneous too and
	// both bytes go; 0xFF after the first is a fill byte; EOI ends; a restart
	// marker has no body; anything else has a 16-bit length. Where Go would stop
	// with an error, or this walk is not sure to see what Go sees (a marker Go does
	// not handle, a second frame header, a segment past the end), ok is false.
	pos := 2
	byteAt := func() (byte, bool) {
		if pos >= len(data) {
			return 0, false
		}
		pos++
		return data[pos-1], true
	}
	for {
		b0, o1 := byteAt()
		b1, o2 := byteAt()
		if !o1 || !o2 {
			break
		}
		for b0 != 0xFF {
			var more bool
			b0, b1 = b1, 0
			if b1, more = byteAt(); !more {
				return finishJPEG(sof, sofMarker, jfif, adobe, adobeTransform)
			}
		}
		marker := b1
		if marker == 0 {
			continue
		}
		for marker == 0xFF {
			var more bool
			if marker, more = byteAt(); !more {
				return finishJPEG(sof, sofMarker, jfif, adobe, adobeTransform)
			}
		}
		if marker == 0xD9 {
			break
		}
		if marker >= 0xD0 && marker <= 0xD7 {
			continue
		}
		if pos+2 > len(data) {
			return 0, 0, false, false
		}
		n := int(binary.BigEndian.Uint16(data[pos:])) - 2
		pos += 2
		if n < 0 || pos+n > len(data) {
			return 0, 0, false, false
		}
		body := data[pos : pos+n]
		pos += n
		switch {
		case marker == 0xC0 || marker == 0xC1 || marker == 0xC2:
			if sof != nil {
				return 0, 0, false, false // Go: multiple SOF markers
			}
			sof, sofMarker = body, marker
		case marker == 0xC4 || marker == 0xDB || marker == 0xDD || marker == 0xFE || (marker >= 0xE1 && marker <= 0xEF && marker != 0xEE):
		case marker == 0xE0:
			if n >= 5 {
				jfif = string(body[:5]) == "JFIF\x00" // the last APP0 decides, as in Go
			}
		case marker == 0xEE:
			if n >= 12 && string(body[:5]) == "Adobe" {
				adobe, adobeTransform = true, body[11]
			}
		case marker == 0xDA:
			// Entropy-coded data: on to the next marker (a stuffed 0xFF00 and a restart marker are data).
			for pos+1 < len(data) {
				if data[pos] == 0xFF && data[pos+1] != 0x00 && !(data[pos+1] >= 0xD0 && data[pos+1] <= 0xD7) {
					break
				}
				pos++
			}
		default:
			return 0, 0, false, false // a marker Go refuses
		}
	}
	return finishJPEG(sof, sofMarker, jfif, adobe, adobeTransform)
}

func finishJPEG(sof []byte, sofMarker byte, jfif, adobe bool, adobeTransform byte) (planes, coef int64, progressive, ok bool) {
	if sof == nil {
		return 0, 0, false, false
	}
	return jpegFrameBytes(sof, sofMarker == 0xC2, jfif, adobe, adobeTransform)
}

func jpegFrameBytes(sof []byte, prog, jfif, adobe bool, adobeTransform byte) (planes, coef int64, progressive, ok bool) {
	if len(sof) < 6 || sof[0] != 8 {
		return 0, 0, false, false
	}
	h, w, nc := int64(binary.BigEndian.Uint16(sof[1:3])), int64(binary.BigEndian.Uint16(sof[3:5])), int(sof[5])
	if h == 0 || w == 0 || (nc != 1 && nc != 3 && nc != 4) || len(sof) < 6+3*nc {
		return 0, 0, false, false
	}
	var maxH, maxV int64 = 1, 1
	hs, vs := make([]int64, nc), make([]int64, nc)
	for c := 0; c < nc; c++ {
		hs[c], vs[c] = int64(sof[7+3*c]>>4), int64(sof[7+3*c]&15)
		if hs[c] < 1 || hs[c] > 4 || vs[c] < 1 || vs[c] > 4 {
			return 0, 0, false, false
		}
		if nc == 1 {
			hs[c], vs[c] = 1, 1 // a grayscale JPEG is one data unit per MCU whatever it says (Go forces 1x1)
		}
		maxH, maxV = max(maxH, hs[c]), max(maxV, vs[c])
	}
	mx, my := (w+8*maxH-1)/(8*maxH), (h+8*maxV-1)/(8*maxV)
	for c := 0; c < nc; c++ {
		blocks := mx * hs[c] * my * vs[c]
		planes += blocks * 64
		coef += blocks * 256
	}
	if !prog {
		coef = 0
	}
	// The conversion buffer, after the scans.
	rgb := nc == 3 && !jfif && ((adobe && adobeTransform == 0) || (sof[6] == 'R' && sof[9] == 'G' && sof[12] == 'B'))
	if nc == 4 || rgb {
		planes += 4 * w * h
	}
	return planes, coef, prog, true
}

// areaScale is src scaled to tw by th by averaging the source pixels each
// destination pixel covers (a box filter, exact for whole ratios, which is the
// right filter for shrinking). It needs memory for the destination and one row
// of sums, nothing in proportion to the source: golang.org/x/image/draw's
// CatmullRom keeps tw*sh*32 bytes of float64 between its two passes (77 MB for a
// 12 megapixel photo at 800 wide, measured), which the pod's 256 MiB cannot
// afford next to the decoded image. Averaging is done on premultiplied 16-bit
// channels and returned as non-premultiplied 8-bit.
func areaScale(src image.Image, tw, th int) *image.NRGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, tw, th))
	acc := make([][4]uint64, tw)
	var px func(x, y int) (r, g, b, a uint32)
	switch m := src.(type) {
	case *image.YCbCr:
		px = func(x, y int) (uint32, uint32, uint32, uint32) {
			r, g, b := color.YCbCrToRGB(m.Y[m.YOffset(x, y)], m.Cb[m.COffset(x, y)], m.Cr[m.COffset(x, y)])
			return uint32(r) * 257, uint32(g) * 257, uint32(b) * 257, 0xffff
		}
	case *image.Gray:
		px = func(x, y int) (uint32, uint32, uint32, uint32) {
			v := uint32(m.Pix[m.PixOffset(x, y)]) * 257
			return v, v, v, 0xffff
		}
	case *image.NRGBA:
		px = func(x, y int) (uint32, uint32, uint32, uint32) {
			i := m.PixOffset(x, y)
			a := uint32(m.Pix[i+3]) * 257
			return uint32(m.Pix[i]) * a / 255, uint32(m.Pix[i+1]) * a / 255, uint32(m.Pix[i+2]) * a / 255, a
		}
	case *image.RGBA:
		px = func(x, y int) (uint32, uint32, uint32, uint32) {
			i := m.PixOffset(x, y)
			return uint32(m.Pix[i]) * 257, uint32(m.Pix[i+1]) * 257, uint32(m.Pix[i+2]) * 257, uint32(m.Pix[i+3]) * 257
		}
	default:
		px = func(x, y int) (uint32, uint32, uint32, uint32) { return src.At(x, y).RGBA() }
	}
	for y := 0; y < th; y++ {
		y0, y1 := y*sh/th, (y+1)*sh/th
		if y1 <= y0 {
			y1 = y0 + 1
		}
		clear(acc)
		for sy := y0; sy < y1; sy++ {
			for x := 0; x < tw; x++ {
				x0, x1 := x*sw/tw, (x+1)*sw/tw
				if x1 <= x0 {
					x1 = x0 + 1
				}
				a := &acc[x]
				for sx := x0; sx < x1; sx++ {
					r, g, b, al := px(sb.Min.X+sx, sb.Min.Y+sy)
					a[0] += uint64(r)
					a[1] += uint64(g)
					a[2] += uint64(b)
					a[3] += uint64(al)
				}
			}
		}
		for x := 0; x < tw; x++ {
			x0, x1 := x*sw/tw, (x+1)*sw/tw
			if x1 <= x0 {
				x1 = x0 + 1
			}
			n := uint64((x1 - x0) * (y1 - y0))
			a := acc[x]
			al := a[3] / n
			if al == 0 {
				continue
			}
			// premultiplied 16-bit averages to non-premultiplied 8-bit
			o := dst.PixOffset(x, y)
			dst.Pix[o] = uint8(min(a[0]/n*0xffff/al, 0xffff) >> 8)
			dst.Pix[o+1] = uint8(min(a[1]/n*0xffff/al, 0xffff) >> 8)
			dst.Pix[o+2] = uint8(min(a[2]/n*0xffff/al, 0xffff) >> 8)
			dst.Pix[o+3] = uint8(al >> 8)
		}
	}
	return dst
}
