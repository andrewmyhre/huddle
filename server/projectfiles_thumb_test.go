package server

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// IMM-2852: thumbnails of project images, over the real broker and client.

// countingReader counts the file bytes the broker handed over and the reads.
type countingReader struct {
	ProjectFileReader
	reads, bytes atomic.Int64
}

type countedBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (b countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.n.Add(int64(n))
	return n, err
}

func (c *countingReader) Content(ctx context.Context, project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
	c.reads.Add(1)
	got, err := c.ProjectFileReader.Content(ctx, project, path, opt)
	if err == nil {
		got.Body = countedBody{got.Body, &c.bytes}
	}
	return got, err
}

type thumbRig struct {
	h       http.Handler
	api     *ProjectFilesAPI
	counter *countingReader
	root    string
}

// newThumbRig serves the view and thumb routes for a caller with
// ProjectFiles: Read in readProject only; the broker holds a folder for
// readProject and one for otherProject.
func newThumbRig(t *testing.T, edit ...func(*ProjectFilesAPI)) *thumbRig {
	t.Helper()
	root := t.TempDir()
	for _, p := range []string{readProject, otherProject} {
		if err := os.Mkdir(filepath.Join(root, broker.ProjectFolder(p)), 0o770); err != nil {
			t.Fatal(err)
		}
	}
	store, err := broker.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := broker.NewServer(store, filesToken, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	c, err := brokerclient.New(brokerclient.Config{BaseURL: ts.URL, Token: filesToken})
	if err != nil {
		t.Fatal(err)
	}
	counter := &countingReader{ProjectFileReader: c}
	authz := &domainGrants{}
	authz.set(grantsIn(readProject, filesRead))
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz)
	api := NewProjectFilesAPI(counter, nil)
	for _, f := range edit {
		f(api)
	}
	for _, err := range []error{
		Register(r, Operation{OperationID: "view", Method: http.MethodGet, Path: ProjectFileContentPath, Permission: InProject(filesRead)}, api.ViewFile),
		Register(r, Operation{OperationID: "thumb", Method: http.MethodGet, Path: ProjectFileThumbPath, Permission: InProject(filesRead)}, api.ThumbFile),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return &thumbRig{h: mustBuild(t, r, nil), api: api, counter: counter, root: root}
}

func (r *thumbRig) put(t *testing.T, project, rel string, data []byte) {
	t.Helper()
	p := filepath.Join(r.root, broker.ProjectFolder(project), rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o660); err != nil {
		t.Fatal(err)
	}
}

func (r *thumbRig) get(project, route, query string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, filesPath(project, route, query), nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	return rec
}

func (r *thumbRig) thumb(path, extra string, hdr ...string) *httptest.ResponseRecorder {
	return r.get(readProject, "/thumb", "?path="+path+extra, hdr...)
}

// ---- image makers ----

func encodePNG(t testing.TB, im image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// photo is a w by h picture with a gradient and noise, so it neither compresses to nothing nor to everything.
func photo(w, h int, noise int) *image.RGBA {
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewSource(1))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			n := 0
			if noise > 0 {
				n = rng.Intn(noise)
			}
			im.SetRGBA(x, y, color.RGBA{uint8((x*255/w + n) & 255), uint8((y*255/h + n) & 255), uint8(((x+y)*127/(w+h) + n) & 255), 255})
		}
	}
	return im
}

func encodeJPEG(t testing.TB, im image.Image, q int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, im, &jpeg.Options{Quality: q}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// withOrientation inserts an Exif APP1 segment holding orientation o after the SOI marker.
func withOrientation(jpg []byte, o int, bigEndian bool) []byte {
	var tiff bytes.Buffer
	var bo binary.ByteOrder = binary.LittleEndian
	tiff.WriteString("II")
	if bigEndian {
		bo, tiff = binary.BigEndian, *bytes.NewBufferString("MM")
	}
	buf := make([]byte, 2)
	bo.PutUint16(buf, 42)
	tiff.Write(buf)
	b4 := make([]byte, 4)
	bo.PutUint32(b4, 8)
	tiff.Write(b4)
	bo.PutUint16(buf, 1) // one entry
	tiff.Write(buf)
	e := make([]byte, 12)
	bo.PutUint16(e[0:], 0x0112)
	bo.PutUint16(e[2:], 3)
	bo.PutUint32(e[4:], 1)
	bo.PutUint16(e[8:], uint16(o))
	tiff.Write(e)
	bo.PutUint32(b4, 0)
	tiff.Write(b4)
	payload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	seg := []byte{0xFF, 0xE1, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}
	out := append([]byte{}, jpg[:2]...)
	out = append(out, seg...)
	out = append(out, payload...)
	return append(out, jpg[2:]...)
}

// zeroBombPNG is a 1-bit grey PNG of w by h whose IDAT is a real zlib stream of zero rows: tens of kilobytes that a decoder
// would inflate to w*h bits, and for which Go's PNG decoder allocates the whole w*h frame first.
func zeroBombPNG(t testing.TB, w, h uint32) []byte {
	t.Helper()
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	chunk := func(kind string, data []byte) {
		_ = binary.Write(&b, binary.BigEndian, uint32(len(data)))
		b.WriteString(kind)
		b.Write(data)
		_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(append([]byte(kind), data...)))
	}
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 1, 0 // 1 bit, greyscale
	chunk("IHDR", ihdr)
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	row := make([]byte, 1+(int(w)+7)/8)
	for y := uint32(0); y < h; y++ {
		_, _ = zw.Write(row)
	}
	_ = zw.Close()
	chunk("IDAT", z.Bytes())
	chunk("IEND", nil)
	return b.Bytes()
}

// bombPNG is a valid PNG signature and IHDR claiming w by h pixels, then IEND: about 60 bytes that would
// decode to gigabytes.
func bombPNG(w, h uint32) []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	chunk := func(kind string, data []byte) {
		_ = binary.Write(&b, binary.BigEndian, uint32(len(data)))
		b.WriteString(kind)
		b.Write(data)
		_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(append([]byte(kind), data...)))
	}
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 6 // 8 bit RGBA
	chunk("IHDR", ihdr)
	chunk("IEND", nil)
	return b.Bytes()
}

const svgBytes = `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><script>alert(1)</script></svg>`

func dims(t *testing.T, data []byte) (int, int) {
	t.Helper()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("answer is not an image: %v", err)
	}
	return cfg.Width, cfg.Height
}

// ---- tests ----

func TestThumbIsABoundedJPEGWithTheContentRoutesHeaders(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	src := encodeJPEG(t, photo(1600, 1200, 40), 92)
	rig.put(t, readProject, "chat_attachments/u1/p.jpg", src)
	rec := rig.thumb("chat_attachments%2Fu1%2Fp.jpg", "")
	if rec.Code != 200 {
		t.Fatalf("thumb = %d %s", rec.Code, rec.Body)
	}
	if w, h := dims(t, rec.Body.Bytes()); w != 800 || h != 600 {
		t.Errorf("thumbnail is %dx%d, want 800x600", w, h)
	}
	want := map[string]string{
		"Content-Type":            "image/jpeg",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": fileCSP,
		"Content-Disposition":     "inline",
		"Cache-Control":           "private, no-cache",
		"Content-Length":          strconv.Itoa(rec.Body.Len()),
	}
	for k, v := range want {
		if got := rec.Header().Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	// The content route's headers for the same file: the shared ones agree.
	view := rig.get(readProject, "/content", "?path=chat_attachments%2Fu1%2Fp.jpg")
	for _, k := range []string{"X-Content-Type-Options", "Content-Security-Policy", "Cache-Control"} {
		if view.Header().Get(k) != rec.Header().Get(k) {
			t.Errorf("%s: content %q, thumb %q", k, view.Header().Get(k), rec.Header().Get(k))
		}
	}
	if rec.Body.Len() >= len(src)/3 {
		t.Errorf("thumbnail %d bytes of an original of %d: not bounded", rec.Body.Len(), len(src))
	}
}

func TestThumbOfAFourMegabytePhoto(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	src := encodeJPEG(t, photo(4000, 3000, 20), 90)
	if len(src) < 3_500_000 || len(src) > 4_500_000 {
		t.Fatalf("the fixture is %d bytes, want about 4 MB", len(src))
	}
	rig.put(t, readProject, "big.jpg", src)
	rec := rig.thumb("big.jpg", "")
	if rec.Code != 200 {
		t.Fatalf("thumb = %d %s", rec.Code, rec.Body)
	}
	if w, h := dims(t, rec.Body.Bytes()); w != 800 || h != 600 {
		t.Errorf("thumbnail is %dx%d", w, h)
	}
	t.Logf("4000x3000 photo: original %d bytes, thumbnail %d bytes", len(src), rec.Body.Len())
	if rec.Body.Len() > 250_000 {
		t.Errorf("thumbnail is %d bytes", rec.Body.Len())
	}
}

func TestThumbWidthParameter(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	rig.put(t, readProject, "a.png", encodePNG(t, photo(400, 200, 0)))
	for _, c := range []struct {
		q            string
		status       int
		wantW, wantH int
	}{
		{"", 200, 400, 200},       // smaller than 800: never enlarged
		{"&w=100", 200, 200, 100}, // w is rounded up to 200, 400 or 800
		{"&w=16", 200, 200, 100},  // the smallest
		{"&w=200", 200, 200, 100},
		{"&w=250", 200, 400, 200}, // the 400 variant
		{"&w=800", 200, 400, 200}, // the largest
		{"&w=15", 422, 0, 0},
		{"&w=801", 422, 0, 0},
		{"&w=abc", 422, 0, 0},
	} {
		rec := rig.thumb("a.png", c.q)
		if rec.Code != c.status {
			t.Errorf("w%q = %d, want %d", c.q, rec.Code, c.status)
			continue
		}
		if c.status == 200 {
			if w, h := dims(t, rec.Body.Bytes()); w != c.wantW || h != c.wantH {
				t.Errorf("w%q gives %dx%d, want %dx%d", c.q, w, h, c.wantW, c.wantH)
			}
		}
	}
	rig.put(t, readProject, "tall.png", encodePNG(t, photo(300, 600, 0)))
	rec := rig.thumb("tall.png", "&w=80")
	if w, h := dims(t, rec.Body.Bytes()); w != 100 || h != 200 {
		t.Errorf("a portrait image at w=80 is %dx%d, want 100x200 (the 200 variant bounds the longest side)", w, h)
	}
	// Spellings of w that round to the same size are one cache entry and one ETag.
	a, b := rig.thumb("tall.png", "&w=201"), rig.thumb("tall.png", "&w=399")
	if a.Header().Get("ETag") != b.Header().Get("ETag") || a.Header().Get("ETag") == rec.Header().Get("ETag") {
		t.Errorf("w=201 and w=399 should share the 400 variant, apart from w=80's")
	}
}

func TestThumbAuthorizationIsTheContentRoutes(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	img := encodePNG(t, photo(20, 20, 0))
	rig.put(t, readProject, "mine.png", img)
	rig.put(t, otherProject, "theirs.png", img)

	// Another project's id: the guard answers before the handler (no ProjectFiles: Read there).
	rig.counter.reads.Store(0)
	for _, route := range []string{"/content", "/thumb"} {
		if rec := rig.get(otherProject, route, "?path=theirs.png"); rec.Code != http.StatusForbidden {
			t.Errorf("GET other project files%s = %d, want 403", route, rec.Code)
		}
	}
	if n := rig.counter.reads.Load(); n != 0 {
		t.Errorf("the broker was asked %d times for a project the caller may not read", n)
	}
	// This project's id with the other project's folder named by path: every spelling is refused as the
	// content route refuses it, and nothing of the other project is returned.
	for _, p := range []string{
		"..%2Fproject-" + otherProject + "-files%2Ftheirs.png",
		"..",
		"a%2F..%2F..%2Ftheirs.png",
		"%2E%2E%2Fproject-" + otherProject + "-files%2Ftheirs.png",
		"%2Fproject-" + otherProject + "-files%2Ftheirs.png",
		"theirs.png",
	} {
		content := rig.get(readProject, "/content", "?path="+p)
		thumb := rig.thumb(p, "")
		if thumb.Code != content.Code {
			t.Errorf("path %q: content %d, thumb %d: they must agree", p, content.Code, thumb.Code)
		}
		if thumb.Code == 200 || thumb.Code < 400 || thumb.Code >= 500 {
			t.Errorf("path %q = %d, want a 4xx", p, thumb.Code)
		}
		if bytes.Contains(thumb.Body.Bytes(), img[:8]) && thumb.Header().Get("Content-Type") != "application/problem+json" {
			t.Errorf("path %q returned image bytes", p)
		}
	}
	if rec := rig.thumb("..", ""); rec.Code != http.StatusBadRequest {
		t.Errorf(".. = %d, want 400 as the content route", rec.Code)
	}
	if rec := rig.thumb("mine.png", ""); rec.Code != 200 {
		t.Errorf("own file = %d", rec.Code)
	}
	// A caller without the permission at all.
	authz := &domainGrants{}
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz)
	api := NewProjectFilesAPI(rig.counter, nil)
	if err := Register(r, Operation{OperationID: "thumb", Method: http.MethodGet, Path: ProjectFileThumbPath, Permission: InProject(filesRead)}, api.ThumbFile); err != nil {
		t.Fatal(err)
	}
	rig.counter.reads.Store(0)
	if rec := serve(t, mustBuild(t, r, nil), http.MethodGet, filesPath(readProject, "/thumb", "?path=mine.png")); rec.Code != http.StatusForbidden {
		t.Errorf("without ProjectFiles: Read = %d, want 403", rec.Code)
	}
	if rig.counter.reads.Load() != 0 {
		t.Errorf("the broker was read for a caller without the permission")
	}
}

func TestThumbNeverMakesAnSVGOrAnythingButFourTypes(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	rig.put(t, readProject, "logo.svg", []byte(svgBytes))
	rig.put(t, readProject, "disguised.png", []byte(svgBytes)) // the broker's media type for this is image/png
	rig.put(t, readProject, "disguised2.jpg", []byte("<svg xmlns='http://www.w3.org/2000/svg'/>"))
	rig.put(t, readProject, "notes.txt", []byte("hello"))
	rig.put(t, readProject, "empty.png", nil)
	rig.put(t, readProject, "a.avif", append([]byte("\x00\x00\x00\x1cftypavif\x00\x00\x00\x00avifmif1miaf"), make([]byte, 64)...))
	rig.put(t, readProject, "doc.pdf", []byte("%PDF-1.4\n"))
	for _, p := range []string{"logo.svg", "disguised.png", "disguised2.jpg", "notes.txt", "empty.png", "a.avif", "doc.pdf"} {
		rec := rig.thumb(p, "")
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s = %d %s, want 415", p, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "<svg") || strings.HasPrefix(rec.Header().Get("Content-Type"), "image/") {
			t.Errorf("%s answered image or svg content: %s", p, rec.Header().Get("Content-Type"))
		}
	}
	// A real PNG saved as .svg is a PNG by its bytes, and a thumbnail of it is a PNG or JPEG, never SVG.
	rig.put(t, readProject, "really.svg", encodePNG(t, photo(10, 10, 0)))
	rec := rig.thumb("really.svg", "")
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Errorf("a PNG named .svg = %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestThumbRefusesADecompressionBombCheaply(t *testing.T) {
	// Not parallel: the allocation measured below is the process's, so no other test may run beside it.
	rig := newThumbRig(t)
	type bomb struct {
		name string
		data []byte
	}
	var bombs []bomb
	// Headers only, claiming up to 4.3 billion pixels (and a product that overflows 32-bit arithmetic).
	for name, dim := range map[string][2]uint32{
		"hdr-65535.png":  {65535, 65535},
		"hdr-100000.png": {100000, 100000},
		"hdr-64mp.png":   {8000, 8000},
		"hdr-1g.png":     {1 << 30, 4},
		"hdr-edge.png":   {6_000_001, 1},
	} {
		bombs = append(bombs, bomb{name, bombPNG(dim[0], dim[1])})
	}
	// Real streams: a few kilobytes of zlib that would inflate to a frame of hundreds of megabytes, the
	// allocation Go's decoder makes before it reads a row.
	bombs = append(bombs, bomb{"idat-64mp.png", zeroBombPNG(t, 8000, 8000)}, bomb{"idat-400mp.png", zeroBombPNG(t, 20000, 20000)})
	for _, b := range bombs {
		if len(b.data) > 100_000 {
			t.Fatalf("%s is %d bytes", b.name, len(b.data))
		}
		rig.put(t, readProject, b.name, b.data)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		rec := rig.thumb(b.name, "")
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "more than 6000000 pixels") {
			t.Errorf("%s = %d %s, want 422 naming the pixel cap", b.name, rec.Code, rec.Body)
		}
		if took > time.Second {
			t.Errorf("%s took %v", b.name, took)
		}
		// Nothing near the decoded frame (64 MB at the smallest of these) was allocated.
		if grew := after.TotalAlloc - before.TotalAlloc; grew > 8<<20 {
			t.Errorf("%s allocated %d bytes", b.name, grew)
		}
	}
	// The cap is the boundary: exactly the cap is within it, one more is not.
	if _, err := checkThumbSource(bombPNG(3_000, 2_000)); err != nil {
		t.Errorf("a header of exactly %d pixels was refused: %v", maxThumbPixelsOther, err)
	}
	if _, err := checkThumbSource(bombPNG(3_000, 2_001)); err == nil || !strings.Contains(err.Error(), "pixels") {
		t.Errorf("a header over the pixel cap: %v", err)
	}
	// 65535 x 65535 overflows 32-bit arithmetic to a small number: it must still be refused for its pixels.
	if _, err := checkThumbSource(bombPNG(65535, 65535)); err == nil || !strings.Contains(err.Error(), "pixels") {
		t.Errorf("65535x65535 was not refused for its pixels: %v", err)
	}
}

func TestThumbOfAnUnsizedBodyIsReadOnlyToTheCap(t *testing.T) {
	t.Parallel()
	var read atomic.Int64
	f := &fakeReadFiles{content: func(project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
		c := contentOf("image/png", "")
		c.Size = -1 // chunked: no length to refuse on
		c.Body = countedBody{io.NopCloser(zeroReader{}), &read}
		return c, nil
	}}
	authz := &domainGrants{}
	authz.set(grantsIn(readProject, filesRead))
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz)
	if err := Register(r, Operation{OperationID: "thumb", Method: http.MethodGet, Path: ProjectFileThumbPath, Permission: InProject(filesRead)}, NewProjectFilesAPI(f, nil).ThumbFile); err != nil {
		t.Fatal(err)
	}
	rec := serve(t, mustBuild(t, r, nil), http.MethodGet, filesPath(readProject, "/thumb", "?path=a.png"))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("an endless body = %d %s, want 413", rec.Code, rec.Body)
	}
	if n := read.Load(); n > maxThumbSourceBytes+1 {
		t.Errorf("%d bytes were read of an endless body, cap %d", n, maxThumbSourceBytes)
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { return len(p), nil }

func TestThumbOfAnOriginalOverTheSizeCapIs413(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	big := append(encodePNG(t, photo(4, 4, 0)), make([]byte, maxThumbSourceBytes)...)
	rig.put(t, readProject, "huge.png", big)
	rec := rig.thumb("huge.png", "")
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a file over %d bytes = %d, want 413", maxThumbSourceBytes, rec.Code)
	}
	if n := rig.counter.bytes.Load(); n > 1<<20 {
		t.Errorf("%d bytes of an oversized file were read", n)
	}
}

func TestThumbIsCachedAndTheCacheFollowsTheFile(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	rig.put(t, readProject, "a.jpg", encodeJPEG(t, photo(900, 700, 30), 90))
	first := rig.thumb("a.jpg", "")
	if first.Code != 200 || first.Header().Get("ETag") == "" {
		t.Fatalf("first = %d etag %q", first.Code, first.Header().Get("ETag"))
	}
	if rig.counter.bytes.Load() == 0 {
		t.Fatal("the first request read nothing")
	}
	rig.counter.bytes.Store(0)
	second := rig.thumb("a.jpg", "")
	if second.Code != 200 || !bytes.Equal(second.Body.Bytes(), first.Body.Bytes()) || second.Header().Get("ETag") != first.Header().Get("ETag") {
		t.Fatalf("second answer differs: %d", second.Code)
	}
	if n := rig.counter.bytes.Load(); n != 0 {
		t.Errorf("a cached thumbnail read %d bytes of the original", n)
	}
	// The browser's If-None-Match: 304, no body, still no read of the file.
	nm := rig.thumb("a.jpg", "", "If-None-Match", first.Header().Get("ETag"))
	if nm.Code != http.StatusNotModified || nm.Body.Len() != 0 {
		t.Errorf("If-None-Match = %d with %d body bytes", nm.Code, nm.Body.Len())
	}
	if nm.Header().Get("X-Content-Type-Options") != "nosniff" || nm.Header().Get("Content-Security-Policy") != fileCSP {
		t.Errorf("a 304 lost the sandbox headers: %v", nm.Header())
	}
	if rig.counter.bytes.Load() != 0 {
		t.Errorf("a 304 read the file")
	}
	// A different width is a different thumbnail.
	if other := rig.thumb("a.jpg", "&w=200"); other.Header().Get("ETag") == first.Header().Get("ETag") || other.Body.Len() >= first.Body.Len() {
		t.Errorf("w=200 shared the 800 entry")
	}

	// The file is replaced: same path, new bytes, a later modification time.
	rig.put(t, readProject, "a.jpg", encodeJPEG(t, photo(900, 700, 200), 90))
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(rig.root, broker.ProjectFolder(readProject), "a.jpg"), later, later); err != nil {
		t.Fatal(err)
	}
	rig.counter.bytes.Store(0)
	replaced := rig.thumb("a.jpg", "", "If-None-Match", first.Header().Get("ETag"))
	if replaced.Code != 200 || bytes.Equal(replaced.Body.Bytes(), first.Body.Bytes()) {
		t.Errorf("a replaced file was answered from the cache or 304: %d", replaced.Code)
	}
	if rig.counter.bytes.Load() == 0 {
		t.Errorf("a replaced file was not read")
	}

	// Moved: the old path is gone at once (404, though its thumbnail is cached), the new one is served.
	if err := os.Rename(filepath.Join(rig.root, broker.ProjectFolder(readProject), "a.jpg"), filepath.Join(rig.root, broker.ProjectFolder(readProject), "b.jpg")); err != nil {
		t.Fatal(err)
	}
	if rec := rig.thumb("a.jpg", ""); rec.Code != http.StatusNotFound {
		t.Errorf("the old path after a move = %d, want 404", rec.Code)
	}
	if rec := rig.thumb("b.jpg", ""); rec.Code != 200 {
		t.Errorf("the new path = %d", rec.Code)
	}
	// Deleted.
	if err := os.Remove(filepath.Join(rig.root, broker.ProjectFolder(readProject), "b.jpg")); err != nil {
		t.Fatal(err)
	}
	if rec := rig.thumb("b.jpg", "", "If-None-Match", replaced.Header().Get("ETag")); rec.Code != http.StatusNotFound {
		t.Errorf("a deleted file = %d, want 404", rec.Code)
	}
}

func TestThumbCacheIsBoundedAndLeastRecentlyUsed(t *testing.T) {
	t.Parallel()
	each := 40 + 1 + thumbEntryOverhead // a body of 40 and a key of one byte
	c := newThumbCache(2*each + each/2) // room for two
	put := func(k string, n int) { c.put(thumbEntry{key: k, body: make([]byte, n)}) }
	put("a", 40)
	put("b", 40)
	if _, ok := c.get("a"); !ok { // a is now the most recent
		t.Fatal("a missing")
	}
	put("c", 40) // over: b, the least recent, goes
	if _, ok := c.get("b"); ok {
		t.Errorf("b survived")
	}
	if _, ok := c.get("a"); !ok {
		t.Errorf("a was evicted although it was used last")
	}
	if c.size > c.max {
		t.Errorf("cache holds %d bytes of %d", c.size, c.max)
	}
	put("big", c.max) // larger than the whole cache: not kept, nothing else lost
	if _, ok := c.get("big"); ok {
		t.Errorf("an entry larger than the cache was kept")
	}
	if _, ok := c.get("a"); !ok {
		t.Errorf("a was lost to an entry that is not kept")
	}
	before := c.size
	put("a", 40) // replacing an entry replaces its size
	if c.size != before {
		t.Errorf("size after replacing a = %d, want %d", c.size, before)
	}
	for i := 0; i < 50; i++ {
		put(strconv.Itoa(i), 30)
		if c.size > c.max || c.order.Len() != len(c.byKey) {
			t.Fatalf("after %d puts: size %d, list %d, map %d", i, c.size, c.order.Len(), len(c.byKey))
		}
	}
}

func TestThumbCacheOfRememberedFailuresIsBounded(t *testing.T) {
	t.Parallel()
	c := newThumbCache(64 << 10) // 64 KiB
	for i := 0; i < 5000; i++ {
		c.put(thumbEntry{key: "bad-file-" + strconv.Itoa(i), fail: &thumbError{422, "x"}, until: time.Now().Add(time.Minute)})
	}
	if c.size > c.max {
		t.Errorf("5000 failures hold %d bytes of %d", c.size, c.max)
	}
	if n := len(c.byKey); n > (64<<10)/thumbEntryOverhead || n != c.order.Len() {
		t.Errorf("%d failures kept in the map (list %d), want at most %d", n, c.order.Len(), (64<<10)/thumbEntryOverhead)
	}
	// Expired ones at the cold end go on the next put, though the cache is not full.
	d := newThumbCache(1 << 20)
	for i := 0; i < 10; i++ {
		d.put(thumbEntry{key: "old" + strconv.Itoa(i), fail: &thumbError{422, "x"}, until: time.Now().Add(-time.Second)})
	}
	// each put sweeps the expired entry at the back, so none pile up
	d.put(thumbEntry{key: "live", body: []byte("x")})
	if len(d.byKey) != 1 {
		t.Errorf("%d entries after the sweep, want 1", len(d.byKey))
	}
}

func TestThumbIsUprightForAnExifOrientedPhoto(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	// A 60x30 picture, red on the left half, blue on the right, stored as a landscape with orientation 6
	// (rotate 90 clockwise to display): shown, it is 30x60 with red on top.
	im := image.NewRGBA(image.Rect(0, 0, 60, 30))
	for y := 0; y < 30; y++ {
		for x := 0; x < 60; x++ {
			if x < 30 {
				im.Set(x, y, color.RGBA{255, 0, 0, 255})
			} else {
				im.Set(x, y, color.RGBA{0, 0, 255, 255})
			}
		}
	}
	plain := encodeJPEG(t, im, 100)
	for _, be := range []bool{false, true} {
		rig.put(t, readProject, "turned.jpg", withOrientation(plain, 6, be))
		if w, h, ok := imageDims(withOrientation(plain, 6, be)); !ok || w != 30 || h != 60 {
			t.Errorf("dims of an orientation-6 60x30 JPEG (bigEndian %v) = %dx%d ok %v, want 30x60", be, w, h, ok)
		}
		rec := rig.thumb("turned.jpg", "")
		if rec.Code != 200 {
			t.Fatalf("thumb = %d", rec.Code)
		}
		out, err := jpeg.Decode(bytes.NewReader(rec.Body.Bytes()))
		if err != nil {
			t.Fatal(err)
		}
		if b := out.Bounds(); b.Dx() != 30 || b.Dy() != 60 {
			t.Fatalf("thumbnail is %dx%d, want 30x60", b.Dx(), b.Dy())
		}
		tr, _, tb, _ := out.At(15, 5).RGBA()
		br, _, bb, _ := out.At(15, 55).RGBA()
		if tr>>8 < 200 || tb>>8 > 60 || bb>>8 < 200 || br>>8 > 60 {
			t.Errorf("the thumbnail is not upright: top R %d B %d, bottom R %d B %d", tr>>8, tb>>8, br>>8, bb>>8)
		}
	}
	// Orientation 1, and a missing or garbage tag, change nothing.
	for _, o := range []int{1, 2, 3, 4} {
		if w, h, _ := imageDims(withOrientation(plain, o, false)); w != 60 || h != 30 {
			t.Errorf("orientation %d dims = %dx%d, want 60x30", o, w, h)
		}
	}
	for _, o := range []int{5, 6, 7, 8} {
		if w, h, _ := imageDims(withOrientation(plain, o, false)); w != 30 || h != 60 {
			t.Errorf("orientation %d dims = %dx%d, want 30x60", o, w, h)
		}
	}
	if w, h, _ := imageDims(withOrientation(plain, 9, false)); w != 60 || h != 30 {
		t.Errorf("orientation 9 (invalid) dims = %dx%d", w, h)
	}
}

func TestOrientMovesPixelsForEveryOrientation(t *testing.T) {
	t.Parallel()
	// 3 wide, 2 high; pixel (x,y) holds 10*y+x+1 in R.
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 3; x++ {
			src.SetNRGBA(x, y, color.NRGBA{uint8(10*y + x + 1), 0, 0, 255})
		}
	}
	// Expected rows of the result for each orientation (EXIF table: how the stored image must be transformed).
	want := map[int][][]uint8{
		2: {{3, 2, 1}, {13, 12, 11}},
		3: {{13, 12, 11}, {3, 2, 1}},
		4: {{11, 12, 13}, {1, 2, 3}},
		5: {{1, 11}, {2, 12}, {3, 13}},
		6: {{11, 1}, {12, 2}, {13, 3}},
		7: {{13, 3}, {12, 2}, {11, 1}},
		8: {{3, 13}, {2, 12}, {1, 11}},
	}
	for o, rows := range want {
		got := orient(src, o)
		if got.Bounds().Dy() != len(rows) || got.Bounds().Dx() != len(rows[0]) {
			t.Errorf("orientation %d is %v", o, got.Bounds())
			continue
		}
		for y, row := range rows {
			for x, v := range row {
				if got.NRGBAAt(x, y).R != v {
					t.Errorf("orientation %d pixel (%d,%d) = %d, want %d", o, x, y, got.NRGBAAt(x, y).R, v)
				}
			}
		}
	}
	if orient(src, 1) != src {
		t.Errorf("orientation 1 copied")
	}
}

func TestThumbFormats(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	// Transparency stays: a PNG answer.
	alpha := image.NewNRGBA(image.Rect(0, 0, 50, 50))
	for y := 0; y < 50; y++ {
		for x := 0; x < 50; x++ {
			alpha.SetNRGBA(x, y, color.NRGBA{200, 10, 10, uint8(x * 5)})
		}
	}
	rig.put(t, readProject, "alpha.png", encodePNG(t, alpha))
	rig.put(t, readProject, "opaque.png", encodePNG(t, photo(50, 50, 0)))
	var g bytes.Buffer
	if err := gif.Encode(&g, photo(30, 20, 0), nil); err != nil {
		t.Fatal(err)
	}
	rig.put(t, readProject, "anim.gif", g.Bytes())
	webp, _ := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	rig.put(t, readProject, "tiny.webp", webp)
	for p, want := range map[string]string{"alpha.png": "image/png", "opaque.png": "image/jpeg", "anim.gif": "image/jpeg", "tiny.webp": "image/png"} {
		rec := rig.thumb(p, "")
		if rec.Code != 200 {
			t.Errorf("%s = %d %s", p, rec.Code, rec.Body)
			continue
		}
		if got := rec.Header().Get("Content-Type"); got != want {
			t.Errorf("%s answered %s, want %s", p, got, want)
		}
	}
	// A corrupt body under a good header is a 422, never a 500.
	rig.put(t, readProject, "broken.png", append(encodePNG(t, photo(40, 40, 5))[:60], bytes.Repeat([]byte{7}, 40)...))
	if rec := rig.thumb("broken.png", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a corrupt PNG = %d, want 422", rec.Code)
	}
}

func TestThumbUnavailableAndBusy(t *testing.T) {
	t.Parallel()
	api := NewProjectFilesAPI(nil, nil)
	if _, err := api.ThumbFile(context.Background(), &ThumbInput{ProjectID: readProject, Path: "a.png"}); err == nil || !strings.Contains(err.Error(), "not available") {
		t.Errorf("without a broker: %v", err)
	}
	// Every slot taken and none freeing: the wait ends in 503, and the decode never starts.
	rig := newThumbRig(t, func(a *ProjectFilesAPI) { a.thumbWait = 50 * time.Millisecond })
	rig.put(t, readProject, "a.png", encodePNG(t, photo(30, 30, 0)))
	rig.api.thumbs()
	for i := 0; i < thumbSlots; i++ {
		rig.api.thumbSem <- struct{}{}
	}
	if rec := rig.thumb("a.png", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no free slot = %d, want 503", rec.Code)
	}
	<-rig.api.thumbSem
	if rec := rig.thumb("a.png", ""); rec.Code != 200 {
		t.Errorf("a free slot = %d, want 200", rec.Code)
	}
	if len(rig.api.thumbSem) != 0 {
		t.Errorf("a finished decode did not give its slot back: %d held", len(rig.api.thumbSem))
	}
}

func TestImageDims(t *testing.T) {
	t.Parallel()
	webp, _ := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	var g bytes.Buffer
	_ = gif.Encode(&g, photo(7, 5, 0), nil)
	for name, c := range map[string]struct {
		data []byte
		w, h int
		ok   bool
	}{
		"png":         {encodePNG(t, photo(30, 20, 0)), 30, 20, true},
		"jpeg":        {encodeJPEG(t, photo(30, 20, 0), 80), 30, 20, true},
		"gif":         {g.Bytes(), 7, 5, true},
		"webp":        {webp, 1, 1, true},
		"bomb header": {bombPNG(65535, 65535), 65535, 65535, true}, // dimensions only, no pixels
		"svg":         {[]byte(svgBytes), 0, 0, false},
		"text":        {[]byte("hello"), 0, 0, false},
		"empty":       {nil, 0, 0, false},
		"truncated":   {encodePNG(t, photo(30, 20, 0))[:20], 0, 0, false},
		"zero width":  {bombPNG(0, 5), 0, 0, false},
	} {
		w, h, ok := imageDims(c.data)
		if w != c.w || h != c.h || ok != c.ok {
			t.Errorf("%s: %dx%d ok %v, want %dx%d ok %v", name, w, h, ok, c.w, c.h, c.ok)
		}
	}
}

func TestJPEGOrientationReadsOnlyTheHeaderSegments(t *testing.T) {
	t.Parallel()
	plain := encodeJPEG(t, photo(8, 8, 0), 80)
	if jpegOrientation(plain) != 1 || jpegOrientation(nil) != 1 || jpegOrientation([]byte{0xFF}) != 1 || jpegOrientation([]byte("not a jpeg")) != 1 {
		t.Errorf("a JPEG without Exif, or not one, is not orientation 1")
	}
	// A truncated segment length, and an Exif block cut short, never panic.
	good := withOrientation(plain, 6, false)
	for n := 0; n < 40 && n < len(good); n++ {
		_ = jpegOrientation(good[:n])
	}
	if jpegOrientation(good) != 6 {
		t.Errorf("orientation 6 not read")
	}
}

func TestThumbKeyCoversEveryTerm(t *testing.T) {
	t.Parallel()
	base := thumbKey(readProject, "a.png", "Mon, 02 Jan 2006 15:04:05 GMT", 100, 800)
	for name, other := range map[string]string{
		"project":       thumbKey(otherProject, "a.png", "Mon, 02 Jan 2006 15:04:05 GMT", 100, 800),
		"path":          thumbKey(readProject, "b.png", "Mon, 02 Jan 2006 15:04:05 GMT", 100, 800),
		"last-modified": thumbKey(readProject, "a.png", "Mon, 02 Jan 2006 15:04:06 GMT", 100, 800),
		"size":          thumbKey(readProject, "a.png", "Mon, 02 Jan 2006 15:04:05 GMT", 101, 800),
		"width":         thumbKey(readProject, "a.png", "Mon, 02 Jan 2006 15:04:05 GMT", 100, 400),
	} {
		if other == base || thumbETag(other) == thumbETag(base) {
			t.Errorf("a different %s has the same key", name)
		}
	}
}

func TestThumbOfTwoFilesWithTheSameSizeAndTimeAreTwoThumbnails(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	solid := func(c color.RGBA) []byte {
		im := image.NewRGBA(image.Rect(0, 0, 40, 40))
		for i := 0; i < len(im.Pix); i += 4 {
			im.Pix[i], im.Pix[i+1], im.Pix[i+2], im.Pix[i+3] = c.R, c.G, c.B, 255
		}
		return encodePNG(t, im)
	}
	red, blue := solid(color.RGBA{250, 0, 0, 255}), solid(color.RGBA{0, 0, 250, 255})
	if len(red) != len(blue) {
		t.Skipf("fixtures differ in size (%d, %d)", len(red), len(blue))
	}
	rig.put(t, readProject, "red.png", red)
	rig.put(t, readProject, "blue.png", blue)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, n := range []string{"red.png", "blue.png"} {
		if err := os.Chtimes(filepath.Join(rig.root, broker.ProjectFolder(readProject), n), at, at); err != nil {
			t.Fatal(err)
		}
	}
	a, b := rig.thumb("red.png", ""), rig.thumb("blue.png", "")
	if a.Code != 200 || b.Code != 200 || bytes.Equal(a.Body.Bytes(), b.Body.Bytes()) || a.Header().Get("ETag") == b.Header().Get("ETag") {
		t.Fatalf("red %d and blue %d answered the same thumbnail", a.Code, b.Code)
	}
}

func TestThumbDecodeThatTakesTooLongIs504AndKeepsItsSlot(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	rig := newThumbRig(t, func(a *ProjectFilesAPI) {
		a.thumbWait = 80 * time.Millisecond
		a.thumbEncode = func([]byte, int) ([]byte, string, error) {
			<-release
			return nil, "", io.ErrUnexpectedEOF
		}
	})
	rig.put(t, readProject, "a.png", encodePNG(t, photo(20, 20, 0)))
	rec := rig.thumb("a.png", "")
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("a decode over the wait = %d, want 504", rec.Code)
	}
	if held := len(rig.api.thumbSem); held != 1 {
		t.Errorf("an abandoned decode holds %d slots, want 1 (it still runs)", held)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for len(rig.api.thumbSem) != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if held := len(rig.api.thumbSem); held != 0 {
		t.Errorf("the slot was not given back when the decode ended: %d held", held)
	}
	if _, ok := rig.api.thumbs().get(thumbKey(readProject, "a.png", "", 0, 800)); ok {
		t.Errorf("a failed decode was cached")
	}
}

func TestThumbPanicInADecodeIsAnErrorNotACrash(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t, func(a *ProjectFilesAPI) {
		a.thumbEncode = func([]byte, int) ([]byte, string, error) { panic("decoder bug") }
	})
	rig.put(t, readProject, "a.png", encodePNG(t, photo(20, 20, 0)))
	if rec := rig.thumb("a.png", ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("a panicking decode = %d, want 500", rec.Code)
	}
	if held := len(rig.api.thumbSem); held != 0 {
		t.Errorf("a panicking decode kept its slot: %d held", held)
	}
}

func TestThumbAnswersNotModifiedWithoutReadingAColdFile(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	rig.put(t, readProject, "a.jpg", encodeJPEG(t, photo(900, 700, 30), 90))
	first := rig.thumb("a.jpg", "")
	etag := first.Header().Get("ETag")
	if first.Code != 200 || etag == "" {
		t.Fatalf("first = %d", first.Code)
	}
	// A restart, or an eviction: the cache is empty but the browser still holds the thumbnail.
	rig.api.thumbCache = newThumbCache(thumbCacheBytes)
	rig.counter.bytes.Store(0)
	rec := rig.thumb("a.jpg", "", "If-None-Match", etag)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("If-None-Match on a cold cache = %d with %d body bytes", rec.Code, rec.Body.Len())
	}
	if n := rig.counter.bytes.Load(); n != 0 {
		t.Errorf("a 304 read %d bytes of the file", n)
	}
	// Another file's ETag is not this file's.
	if rec := rig.thumb("a.jpg", "", "If-None-Match", `"nope"`); rec.Code != 200 {
		t.Errorf("a stale ETag = %d, want 200", rec.Code)
	}
}

func TestThumbNeedsAPath(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	rig.counter.reads.Store(0)
	for _, q := range []string{"?path=", ""} {
		content := rig.get(readProject, "/content", q)
		thumb := rig.get(readProject, "/thumb", q)
		if thumb.Code != http.StatusBadRequest && thumb.Code != http.StatusUnprocessableEntity {
			t.Errorf("thumb %q = %d", q, thumb.Code)
		}
		if q == "?path=" && (thumb.Code != http.StatusBadRequest || content.Code != http.StatusBadRequest) {
			t.Errorf("an empty path: content %d, thumb %d, want both 400", content.Code, thumb.Code)
		}
	}
	if n := rig.counter.reads.Load(); n != 0 {
		t.Errorf("the broker was asked %d times for no path", n)
	}
}

// ---- review fixes: WebP frames, queueing, quantized widths, pinned guards ----

func riff(chunks ...[]byte) []byte {
	var body bytes.Buffer
	body.WriteString("WEBP")
	for _, c := range chunks {
		body.Write(c)
	}
	out := append([]byte("RIFF\x00\x00\x00\x00"), body.Bytes()...)
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8))
	return out
}

func chunk(kind string, payload []byte) []byte {
	b := append([]byte(kind), 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(payload)))
	b = append(b, payload...)
	if len(payload)&1 == 1 {
		b = append(b, 0)
	}
	return b
}

func vp8x(w, h int) []byte {
	p := make([]byte, 10)
	w--
	h--
	p[4], p[5], p[6] = byte(w), byte(w>>8), byte(w>>16)
	p[7], p[8], p[9] = byte(h), byte(h>>8), byte(h>>16)
	return chunk("VP8X", p)
}

// vp8Frame is a "VP8 " chunk whose key-frame header declares w by h.
func vp8Frame(w, h int) []byte {
	p := []byte{0x10, 0, 0, 0x9d, 0x01, 0x2a, byte(w), byte(w >> 8), byte(h), byte(h >> 8), 0, 0}
	return chunk("VP8 ", p)
}

// vp8lFrame is a "VP8L" chunk whose header declares w by h.
func vp8lFrame(w, h int) []byte {
	bits := uint32(w-1) | uint32(h-1)<<14
	p := append([]byte{0x2f}, 0, 0, 0, 0, 0, 0)
	binary.LittleEndian.PutUint32(p[1:], bits)
	return chunk("VP8L", p)
}

func TestThumbRefusesAWebPWhoseFrameIsBiggerThanItsCanvas(t *testing.T) {
	// Not parallel: allocation is measured process-wide.
	rig := newThumbRig(t)
	cases := map[string][]byte{
		"vp8-bomb.webp":        riff(vp8x(1, 1), vp8Frame(16383, 16383)),
		"vp8l-bomb.webp":       riff(vp8x(1, 1), vp8lFrame(16383, 16383)),
		"plain-vp8.webp":       riff(vp8Frame(16383, 16383)),
		"plain-vp8l.webp":      riff(vp8lFrame(16383, 16383)),
		"two-frames.webp":      riff(vp8Frame(10, 10), vp8lFrame(16383, 16383)),
		"anim.webp":            riff(vp8x(10, 10), chunk("ANIM", make([]byte, 6)), vp8Frame(10, 10)),
		"agrees-but-big.webp":  riff(vp8x(4000, 4000), vp8Frame(4000, 4000)),
		"same-two-frames.webp": riff(vp8Frame(10, 10), vp8Frame(10, 10)),
		"narrow-canvas.webp":   riff(vp8x(9, 10), vp8Frame(10, 10)),
		"short-canvas.webp":    riff(vp8x(10, 9), vp8Frame(10, 10)),
		"narrow-canvas-l.webp": riff(vp8x(9, 10), vp8lFrame(10, 10)),
		"short-canvas-l.webp":  riff(vp8x(10, 9), vp8lFrame(10, 10)),
		"no-frame.webp":        riff(vp8x(10, 10)),
		"tall-l.webp":          riff(vp8lFrame(10, 10), vp8lFrame(10, 11)),
		"wide-l.webp":          riff(vp8lFrame(10, 10), vp8lFrame(11, 10)),
	}
	for name, data := range cases {
		rig.put(t, readProject, name, data)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		rec := rig.thumb(name, "")
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d %s, want 422", name, rec.Code, rec.Body)
		}
		if took > time.Second || after.TotalAlloc-before.TotalAlloc > 8<<20 {
			t.Errorf("%s took %v and allocated %d bytes", name, took, after.TotalAlloc-before.TotalAlloc)
		}
		// A truthful header over the cap still has its size recorded (only the thumbnail is refused).
		consistent := strings.HasPrefix(name, "plain-") || strings.HasPrefix(name, "agrees-")
		if w, h, ok := imageDims(data); ok && !consistent {
			t.Errorf("%s: dims %dx%d recorded for a refused WebP", name, w, h)
		}
	}
	// A frame that agrees with its canvas, within the cap, is read.
	ok := riff(vp8x(300, 200), vp8Frame(300, 200))
	if w, h, good := imageDims(ok); !good || w != 300 || h != 200 {
		t.Errorf("a consistent VP8X = %dx%d ok %v", w, h, good)
	}
	if w, h, good := imageDims(riff(vp8lFrame(40, 30))); !good || w != 40 || h != 30 {
		t.Errorf("a plain VP8L = %dx%d ok %v", w, h, good)
	}
	// Chunks run past the data, or the header is cut: refused, not a panic.
	whole := riff(vp8x(300, 200), vp8Frame(300, 200))
	for n := 0; n < len(whole); n++ {
		_, _, _ = imageDims(whole[:n])
	}
}

func TestThumbQueueIsBoundedAndHoldsNoBuffers(t *testing.T) {
	// Not parallel: allocation is measured process-wide.
	rig := newThumbRig(t, func(a *ProjectFilesAPI) { a.thumbWait = 1500 * time.Millisecond })
	big := append(encodePNG(t, photo(10, 10, 0)), make([]byte, 5<<20)...)
	rig.put(t, readProject, "big.png", big)
	rig.api.thumbs()
	rig.api.thumbSem <- struct{}{} // the one slot is busy for the whole test
	const n = 24
	type res struct {
		code int
		took time.Duration
	}
	out := make(chan res, n)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for i := 0; i < n; i++ {
		go func() {
			start := time.Now()
			rec := rig.thumb("big.png", "")
			out <- res{rec.Code, time.Since(start)}
		}()
	}
	prompt := 0
	for i := 0; i < n; i++ {
		r := <-out
		if r.code != http.StatusServiceUnavailable {
			t.Errorf("a request beyond the busy slot = %d, want 503", r.code)
		}
		if r.took < time.Second {
			prompt++
		}
	}
	runtime.ReadMemStats(&after)
	// thumbWaiters may wait out the 1.5 s; every other request is refused at once.
	if prompt < n-thumbWaiters {
		t.Errorf("%d of %d refused promptly, want at least %d", prompt, n, n-thumbWaiters)
	}
	if got := rig.counter.bytes.Load(); got != 0 {
		t.Errorf("%d bytes of the file were read although no slot was free", got)
	}
	if grew := after.TotalAlloc - before.TotalAlloc; grew > int64ToU(16<<20) {
		t.Errorf("a flood of %d requests allocated %d bytes (the file is %d)", n, grew, len(big))
	}
	if q := rig.api.thumbQueued.Load(); q != 0 {
		t.Errorf("%d waiters left counted", q)
	}
}

func int64ToU(n int64) uint64 { return uint64(n) }

func TestThumbRemembersADecodeFailureBriefly(t *testing.T) {
	t.Parallel()
	rig := newThumbRig(t)
	rig.put(t, readProject, "broken.png", append(encodePNG(t, photo(40, 40, 5))[:60], bytes.Repeat([]byte{7}, 40)...))
	if rec := rig.thumb("broken.png", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("first = %d", rec.Code)
	}
	rig.counter.bytes.Store(0)
	if rec := rig.thumb("broken.png", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("second = %d", rec.Code)
	}
	if n := rig.counter.bytes.Load(); n != 0 {
		t.Errorf("a remembered failure read %d bytes again", n)
	}
	// A replaced file is tried again.
	rig.put(t, readProject, "broken.png", encodePNG(t, photo(40, 40, 5)))
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(rig.root, broker.ProjectFolder(readProject), "broken.png"), later, later); err != nil {
		t.Fatal(err)
	}
	if rec := rig.thumb("broken.png", ""); rec.Code != 200 {
		t.Errorf("a replaced file = %d, want 200", rec.Code)
	}
	// And the memory ends: an entry past its time is a miss.
	c := newThumbCache(1000)
	c.put(thumbEntry{key: "k", fail: &thumbError{422, "x"}, until: time.Now().Add(-time.Second)})
	if _, ok := c.get("k"); ok {
		t.Errorf("an expired failure was served")
	}
	c.put(thumbEntry{key: "k", fail: &thumbError{422, "x"}, until: time.Now().Add(time.Minute)})
	if e, ok := c.get("k"); !ok || e.fail == nil {
		t.Errorf("a live failure was not served")
	}
	// A 5xx or a timeout is never remembered.
	slow := newThumbRig(t, func(a *ProjectFilesAPI) {
		a.thumbEncode = func([]byte, int) ([]byte, string, error) { return nil, "", io.ErrUnexpectedEOF }
	})
	slow.put(t, readProject, "a.png", encodePNG(t, photo(20, 20, 0)))
	if rec := slow.thumb("a.png", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("an encoder error = %d", rec.Code)
	}
	slow.counter.bytes.Store(0)
	slow.thumb("a.png", "")
	if slow.counter.bytes.Load() == 0 {
		t.Errorf("a 500 was remembered")
	}
}

func init() {
	// A format the sniffer does not know, whose header the image package reads: the type guards
	// of imageDims must not trust DecodeConfig alone.
	image.RegisterFormat("fake", "FAKE", func(io.Reader) (image.Image, error) { return nil, io.EOF },
		func(io.Reader) (image.Config, error) { return image.Config{Width: 10, Height: 10}, nil })
}

func TestImageDimsTrustsTheBytesNotTheDecoder(t *testing.T) {
	t.Parallel()
	// DecodeConfig accepts this (a registered format), sniffing does not: no size, no thumbnail.
	fake := []byte("FAKE-not-an-image-we-know")
	if _, _, err := image.DecodeConfig(bytes.NewReader(fake)); err != nil {
		t.Fatalf("the fixture is not read by DecodeConfig: %v", err)
	}
	if w, h, ok := imageDims(fake); ok {
		t.Errorf("an unknown type got dims %dx%d", w, h)
	}
	if _, err := checkThumbSource(fake); err == nil {
		t.Errorf("an unknown type passed the thumbnail check")
	}
	// A GIF whose screen is 0x0: DecodeConfig answers (0, 0) without an error.
	gif0 := []byte("GIF89a\x00\x00\x00\x00\x00\x00\x00\x2c\x00\x00\x00\x00\x00\x00\x00\x00\x00\x02\x02\x44\x01\x00\x3b")
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(gif0)); err != nil || cfg.Width != 0 {
		t.Fatalf("the fixture does not read as a 0x0 GIF: %v %v", cfg, err)
	}
	if w, h, ok := imageDims(gif0); ok {
		t.Errorf("a 0x0 GIF got dims %dx%d", w, h)
	}
	if _, err := checkThumbSource(gif0); err == nil {
		t.Errorf("a 0x0 GIF passed the thumbnail check")
	}
}

func TestThumbCapsFollowTheFormat(t *testing.T) {
	t.Parallel()
	if _, err := checkThumbSource(encodeJPEG(t, photo(4000, 3000, 0), 50)); err != nil {
		t.Errorf("a 12 megapixel JPEG was refused: %v", err)
	}
	// A JPEG header over 16 MP and a PNG header over 6 MP.
	big := encodeJPEG(t, photo(64, 64, 0), 50)
	// patch the SOF0 dimensions in place (height, width at offsets after the marker)
	for i := 0; i+9 < len(big); i++ {
		if big[i] == 0xFF && big[i+1] == 0xC0 {
			binary.BigEndian.PutUint16(big[i+5:], 4001)
			binary.BigEndian.PutUint16(big[i+7:], 4001)
			break
		}
	}
	if _, err := checkThumbSource(big); err == nil || !strings.Contains(err.Error(), "16000000") {
		t.Errorf("a 16.008 MP JPEG header: %v", err)
	}
	if _, err := checkThumbSource(bombPNG(2500, 2500)); err == nil || !strings.Contains(err.Error(), "6000000") {
		t.Errorf("a 6.25 MP PNG header: %v", err)
	}
}

func TestThumbOnlyDecodeFailuresAreRemembered(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	rig := newThumbRig(t, func(a *ProjectFilesAPI) {
		a.thumbEncode = func(data []byte, w int) ([]byte, string, error) {
			if calls.Add(1) == 1 {
				return nil, "", &thumbError{http.StatusServiceUnavailable, "busy"}
			}
			return encodeThumb(data, w)
		}
	})
	rig.put(t, readProject, "a.png", encodePNG(t, photo(20, 20, 0)))
	if rec := rig.thumb("a.png", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("first = %d", rec.Code)
	}
	if rec := rig.thumb("a.png", ""); rec.Code != 200 {
		t.Errorf("a 503 was remembered: second = %d", rec.Code)
	}
}

func TestThumbReadErrorGivesTheSlotBack(t *testing.T) {
	t.Parallel()
	f := &fakeReadFiles{content: func(project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error) {
		c := contentOf("image/png", "")
		c.Size = -1
		c.Body = io.NopCloser(errReader{})
		return c, nil
	}}
	authz := &domainGrants{}
	authz.set(grantsIn(readProject, filesRead))
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz)
	api := NewProjectFilesAPI(f, nil)
	if err := Register(r, Operation{OperationID: "thumb", Method: http.MethodGet, Path: ProjectFileThumbPath, Permission: InProject(filesRead)}, api.ThumbFile); err != nil {
		t.Fatal(err)
	}
	h := mustBuild(t, r, nil)
	if rec := serve(t, h, http.MethodGet, filesPath(readProject, "/thumb", "?path=a.png")); rec.Code < 500 {
		t.Fatalf("a failing body = %d", rec.Code)
	}
	if held := len(api.thumbSem); held != 0 {
		t.Errorf("a failed read kept the slot: %d held", held)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestThumbWebPFramesDirectly(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		data []byte
		w, h int
		ok   bool
	}{
		"vp8":              {riff(vp8Frame(10, 20)), 10, 20, true},
		"vp8l":             {riff(vp8lFrame(30, 40)), 30, 40, true},
		"vp8x agrees":      {riff(vp8x(30, 40), vp8lFrame(30, 40)), 30, 40, true},
		"canvas narrower":  {riff(vp8x(29, 40), vp8lFrame(30, 40)), 0, 0, false},
		"canvas shorter":   {riff(vp8x(30, 39), vp8lFrame(30, 40)), 0, 0, false},
		"canvas wider":     {riff(vp8x(31, 40), vp8Frame(30, 40)), 0, 0, false},
		"canvas taller":    {riff(vp8x(30, 41), vp8Frame(30, 40)), 0, 0, false},
		"vp8l width only":  {riff(vp8lFrame(30, 40), vp8lFrame(31, 40)), 0, 0, false},
		"vp8l height only": {riff(vp8lFrame(30, 40), vp8lFrame(30, 41)), 0, 0, false},
		"not riff":         {[]byte("RIFX\x00\x00\x00\x00WEBP"), 0, 0, false},
	} {
		w, h, err := webpFrames(c.data)
		if (err == nil) != c.ok || w != c.w || h != c.h {
			t.Errorf("%s: %dx%d err %v, want %dx%d ok %v", name, w, h, err, c.w, c.h, c.ok)
		}
	}
}

func TestThumbRemembersASlowDecodeToo(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	release := make(chan struct{})
	var once sync.Once
	closeRelease := func() { once.Do(func() { close(release) }) }
	t.Cleanup(closeRelease)
	rig := newThumbRig(t, func(a *ProjectFilesAPI) {
		// Far above any scheduling delay. The first request gets its 504 from
		// this timeout, so it must not be cut short by a slow runner. A correct
		// repeat is answered from the remembered failure and never reaches this
		// wait. A repeat that did wait for the decode slot would either enter
		// the decode again (calls == 2) or hit this timeout (503), and the
		// assertions below catch both.
		a.thumbWait = time.Second
		a.thumbEncode = func([]byte, int) ([]byte, string, error) {
			calls.Add(1)
			<-release // a retried decode blocks here until the test lets go
			return nil, "", io.ErrUnexpectedEOF
		}
	})
	rig.put(t, readProject, "slow.png", encodePNG(t, photo(20, 20, 0)))
	if rec := rig.thumb("slow.png", ""); rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("first = %d, want 504", rec.Code)
	}
	// The first decode still holds its slot: release is open until the test closes it below.
	rec := rig.thumb("slow.png", "")
	if rec.Code != http.StatusGatewayTimeout {
		t.Errorf("repeat = %d, want the remembered 504", rec.Code)
	}
	if calls.Load() != 1 {
		t.Errorf("%d decodes started for one slow file", calls.Load())
	}
	// Let the held decode finish, so the replaced file below is not queued behind it.
	closeRelease()
	// A replaced file is a different version and is tried.
	rig.put(t, readProject, "slow.png", encodePNG(t, photo(21, 21, 0)))
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(rig.root, broker.ProjectFolder(readProject), "slow.png"), later, later); err != nil {
		t.Fatal(err)
	}
	if rec := rig.thumb("slow.png", ""); rec.Code == http.StatusGatewayTimeout && calls.Load() == 1 {
		t.Errorf("a replaced file was not tried again")
	}
}

// sofJPEG is the header of a JPEG, SOI then a frame header then a start of scan with no data: all a
// bomb needs, since the decoder allocates from the frame header before it reads a scan.
func sofJPEG(marker byte, w, h int, sampling ...byte) []byte {
	sof := []byte{8, byte(h >> 8), byte(h), byte(w >> 8), byte(w), byte(len(sampling))}
	for i, hv := range sampling {
		sof = append(sof, byte(i+1), hv, 0)
	}
	out := []byte{0xFF, 0xD8, 0xFF, marker, byte((len(sof) + 2) >> 8), byte(len(sof) + 2)}
	out = append(out, sof...)
	return append(out, 0xFF, 0xDA, 0x00, 0x08, 0x01, 0x01, 0x00, 0x00, 0x3f, 0x00)
}

func TestThumbRefusesAProgressiveJPEGByItsCoefficientBuffers(t *testing.T) {
	// Not parallel: allocation is measured process-wide.
	rig := newThumbRig(t)
	cases := map[string][]byte{
		"prog-444.jpg":  sofJPEG(0xC2, 4000, 4000, 0x11, 0x11, 0x11), // 228 MB of coefficients in the decoder
		"prog-420.jpg":  sofJPEG(0xC2, 4000, 4000, 0x22, 0x11, 0x11), // 114 MB
		"prog-gray.jpg": sofJPEG(0xC2, 4000, 4000, 0x11),             // 16M pixels, 64 MB
		"prog-cmyk.jpg": sofJPEG(0xC2, 2000, 2000, 0x11, 0x11, 0x11, 0x11),
	}
	// A real 12 megapixel 4:2:0 progressive photo (PIL, quality 60): 72 MiB of coefficients, 90 MiB in all.
	real12, err := os.ReadFile("testdata/progressive-4000x3000.jpg")
	if err != nil {
		t.Fatal(err)
	}
	cases["real-prog-12mp.jpg"] = real12
	for name, data := range cases {
		rig.put(t, readProject, name, data)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		rec := rig.thumb(name, "")
		took := time.Since(start)
		runtime.ReadMemStats(&after)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "decode") {
			t.Errorf("%s = %d %s, want 422", name, rec.Code, rec.Body)
		}
		if took > time.Second || after.TotalAlloc-before.TotalAlloc > 8<<20 {
			t.Errorf("%s took %v and allocated %d bytes", name, took, after.TotalAlloc-before.TotalAlloc)
		}
	}
	// A real progressive photo within the budget is thumbnailed end to end.
	small, err := os.ReadFile("testdata/progressive-640x480.jpg")
	if err != nil {
		t.Fatal(err)
	}
	rig.put(t, readProject, "small-prog.jpg", small)
	rec := rig.thumb("small-prog.jpg", "")
	if rec.Code != 200 {
		t.Fatalf("a 640x480 progressive JPEG = %d %s", rec.Code, rec.Body)
	}
	if w, h := dims(t, rec.Body.Bytes()); w != 640 || h != 480 {
		t.Errorf("thumbnail %dx%d", w, h)
	}
	// Where the line falls: the byte budget, not a pixel count.
	for _, c := range []struct {
		name string
		hdr  []byte
		ok   bool
	}{
		{"baseline 12MP 4:2:0", sofJPEG(0xC0, 4000, 3000, 0x22, 0x11, 0x11), true},
		{"baseline 12MP 4:4:4", sofJPEG(0xC0, 4000, 3000, 0x11, 0x11, 0x11), true},
		{"baseline 16MP 4:4:4 is 48 MiB of planes", sofJPEG(0xC0, 4000, 4000, 0x11, 0x11, 0x11), true},
		{"progressive 8MP 4:2:0", sofJPEG(0xC2, 4000, 2000, 0x22, 0x11, 0x11), true},
		{"progressive 12MP 4:2:0", sofJPEG(0xC2, 4000, 3000, 0x22, 0x11, 0x11), false},
		{"progressive 4MP 4:4:4", sofJPEG(0xC2, 2000, 2000, 0x11, 0x11, 0x11), true},
		{"progressive 5MP 4:4:4", sofJPEG(0xC2, 2500, 2000, 0x11, 0x11, 0x11), false},
		{"arithmetic coded", sofJPEG(0xC9, 100, 100, 0x11, 0x11, 0x11), false},
		{"lossless", sofJPEG(0xC3, 100, 100, 0x11), false},
		{"12 bit", append([]byte{0xFF, 0xD8, 0xFF, 0xC0, 0, 11, 12, 0, 8, 0, 8, 1, 1, 0x11, 0}, 0xFF, 0xDA), false},
	} {
		_, err := checkThumbSource(c.hdr)
		if (err == nil) != c.ok {
			t.Errorf("%s: err %v, want ok %v", c.name, err, c.ok)
		}
	}
}

// patchIDs sets the component ids of a Go-encoded 3-component JPEG, in its SOF and its SOS.
func patchIDs(t *testing.T, jpg []byte, ids [3]byte) []byte {
	t.Helper()
	out := append([]byte{}, jpg...)
	sof := bytes.Index(out, []byte{0xFF, 0xC0})
	sos := bytes.Index(out, []byte{0xFF, 0xDA})
	if sof < 0 || sos < 0 {
		t.Fatal("no SOF or SOS")
	}
	for c := 0; c < 3; c++ {
		out[sof+10+3*c] = ids[c]
		out[sos+5+2*c] = ids[c]
	}
	return out
}

// withSegment inserts a marker segment (marker, payload) right after the SOI.
func withSegment(jpg []byte, marker byte, payload []byte) []byte {
	seg := append([]byte{0xFF, marker, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}, payload...)
	return append(append(append([]byte{}, jpg[:2]...), seg...), jpg[2:]...)
}

func segment(marker byte, payload []byte) []byte {
	return append([]byte{0xFF, marker, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}, payload...)
}

// rawAfterSOI inserts raw bytes right after the SOI.
func rawAfterSOI(jpg, raw []byte) []byte {
	return append(append(append([]byte{}, jpg[:2]...), raw...), jpg[2:]...)
}

// beforeEOI inserts a segment after the scan, before the EOI.
func beforeEOI(jpg []byte, marker byte, payload []byte) []byte {
	seg := append([]byte{0xFF, marker, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}, payload...)
	n := len(jpg) - 2
	return append(append(append([]byte{}, jpg[:n]...), seg...), jpg[n:]...)
}

func TestJPEGDecodeBytesCountsGosConversionBuffer(t *testing.T) {
	// Not parallel: allocation is measured process-wide.
	base := encodeJPEG(t, photo(1000, 1000, 10), 80) // Go's encoder: 4:2:0, ids 1 2 3, no APP0
	rgbIDs := patchIDs(t, base, [3]byte{'R', 'G', 'B'})
	adobe := func(transform byte) []byte {
		return append(append([]byte("Adobe\x00\x64\x00\x00\x00\x00"), transform), 0)[:12]
	}
	cases := []struct {
		name string
		data []byte
		rgb  bool
	}{
		{"YCbCr ids", base, false},
		{"RGB ids", rgbIDs, true},
		{"RGB ids with JFIF", withSegment(rgbIDs, 0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")), false},
		{"RGB ids with JFIF after the scan", beforeEOI(rgbIDs, 0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")), false},
		{"Adobe transform 0", withSegment(base, 0xEE, adobe(0)), true},
		{"Adobe transform 0 after the scan", beforeEOI(base, 0xEE, adobe(0)), true},
		{"Adobe transform 1", withSegment(base, 0xEE, adobe(1)), false},
		{"Adobe transform 0 with JFIF", withSegment(withSegment(base, 0xEE, adobe(0)), 0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")), false},
		// Go's decode loop treats "\xff\x00" and any byte that is not 0xff before a marker as extraneous data
		// and reads on: a length-less reading would jump over the Adobe segment that follows.
		{"Adobe 0 after FF 00 00 12", rawAfterSOI(base, append([]byte{0xFF, 0x00, 0x00, 0x12}, segment(0xEE, adobe(0))...)), true},
		{"Adobe 0 after FF 00 FF 00", rawAfterSOI(base, append([]byte{0xFF, 0x00, 0xFF, 0x00}, segment(0xEE, adobe(0))...)), true},
		{"Adobe 0 after junk", rawAfterSOI(base, append([]byte("junk"), segment(0xEE, adobe(0))...)), true},
		{"Adobe 0 behind fill bytes", rawAfterSOI(base, append([]byte{0xFF, 0xFF, 0xFF}, segment(0xEE, adobe(0))[1:]...)), true},
		{"Adobe 0 after a restart marker", rawAfterSOI(base, append([]byte{0xFF, 0xD3}, segment(0xEE, adobe(0))...)), true},
		// APP0: the last one decides, not the first or any.
		{"JFIF then not JFIF (RGB ids)", rawAfterSOI(rgbIDs, append(segment(0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")), segment(0xE0, []byte("NOTJF\x00\x01\x01\x00"))...)), true},
		{"not JFIF then JFIF (RGB ids)", rawAfterSOI(rgbIDs, append(segment(0xE0, []byte("NOTJF\x00\x01\x01\x00")), segment(0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"))...)), false},
		{"an APP0 shorter than 5 bytes leaves JFIF alone", rawAfterSOI(rgbIDs, append(segment(0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")), segment(0xE0, []byte("JF"))...)), false},
	}
	for _, c := range cases {
		planes, _, _, ok := jpegDecodeBytes(c.data)
		if !ok {
			t.Errorf("%s: header refused", c.name)
			continue
		}
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		img, err := jpeg.Decode(bytes.NewReader(c.data))
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		_, isRGBA := img.(*image.RGBA)
		if isRGBA != c.rgb {
			t.Errorf("%s: Go made %T, the test expects rgb=%v", c.name, img, c.rgb)
		}
		const slack = 256 << 10 // tables and the decoder struct
		measured := int64(after.TotalAlloc - before.TotalAlloc)
		if measured > planes+slack {
			t.Errorf("%s: counted %d bytes, Go allocated %d", c.name, planes, measured)
		}
		t.Logf("%s: counted %d, Go allocated %d", c.name, planes, measured)
		if c.rgb != (planes > 3<<20) {
			t.Errorf("%s: counted %d bytes, rgb=%v", c.name, planes, c.rgb)
		}
	}
}

func TestThumbRefusesWhatTheConversionBufferPushesOverTheBudget(t *testing.T) {
	// Not parallel: allocation is measured process-wide.
	rig := newThumbRig(t)
	// 4000x4000 baseline 4:2:0: 24 MB of planes, and with RGB ids 88 MB in all (measured on Go 1.27.4).
	ycc := sofJPEG(0xC0, 4000, 4000, 0x22, 0x11, 0x11)
	rgb := append([]byte{}, ycc...)
	sof := bytes.Index(rgb, []byte{0xFF, 0xC0})
	rgb[sof+10], rgb[sof+13], rgb[sof+16] = 'R', 'G', 'B'
	cmyk := sofJPEG(0xC0, 4000, 4000, 0x11, 0x11, 0x11, 0x11)
	for name, c := range map[string]struct {
		data []byte
		ok   bool
	}{
		"ycc-16mp.jpg":  {ycc, true},
		"rgb-16mp.jpg":  {rgb, false},
		"cmyk-16mp.jpg": {cmyk, false},
	} {
		if _, err := checkThumbSource(c.data); (err == nil) != c.ok {
			t.Errorf("%s: checkThumbSource = %v, want ok %v", name, err, c.ok)
		}
		if c.ok {
			continue
		}
		rig.put(t, readProject, name, c.data)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		rec := rig.thumb(name, "")
		runtime.ReadMemStats(&after)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d %s, want 422", name, rec.Code, rec.Body)
		}
		if after.TotalAlloc-before.TotalAlloc > 8<<20 {
			t.Errorf("%s allocated %d bytes", name, after.TotalAlloc-before.TotalAlloc)
		}
	}
	// An ordinary 12 megapixel YCbCr phone photo is still thumbnailed.
	if _, err := checkThumbSource(encodeJPEG(t, photo(4000, 3000, 0), 50)); err != nil {
		t.Errorf("a 12 MP baseline photo: %v", err)
	}
	// A grayscale file whatever sampling it declares is counted as one data unit per MCU (Go forces 1x1).
	for _, hv := range []byte{0x11, 0x21, 0x22, 0x44} {
		planes, _, _, ok := jpegDecodeBytes(sofJPEG(0xC0, 4000, 3000, hv))
		if !ok || planes > 12_100_000 {
			t.Errorf("gray %#x: planes %d ok %v, want about 12 MB", hv, planes, ok)
		}
	}
}

func TestAreaScaleAveragesTheCoveredPixels(t *testing.T) {
	t.Parallel()
	// 4x2 NRGBA: left 2x2 black and white columns, right 2x2 half-transparent red over opaque.
	src := image.NewNRGBA(image.Rect(0, 0, 4, 2))
	for y := 0; y < 2; y++ {
		src.SetNRGBA(0, y, color.NRGBA{0, 0, 0, 255})
		src.SetNRGBA(1, y, color.NRGBA{255, 255, 255, 255})
		src.SetNRGBA(2, y, color.NRGBA{200, 0, 0, 0})
		src.SetNRGBA(3, y, color.NRGBA{200, 0, 0, 255})
	}
	got := areaScale(src, 2, 1)
	if c := got.NRGBAAt(0, 0); c.R < 126 || c.R > 128 || c.G != c.R || c.A != 255 {
		t.Errorf("black and white average to %v, want grey 127", c)
	}
	// One transparent and one opaque red pixel: alpha averages to half, the colour stays red (premultiplied average).
	if c := got.NRGBAAt(1, 0); c.R < 198 || c.A < 126 || c.A > 128 {
		t.Errorf("the transparent half = %v, want red at alpha 127", c)
	}
	// A fully transparent area stays transparent, an opaque one is not darkened, a 1x1 target is the mean.
	if c := areaScale(image.NewNRGBA(image.Rect(0, 0, 4, 4)), 1, 1).NRGBAAt(0, 0); c.A != 0 {
		t.Errorf("transparent -> %v", c)
	}
	if c := areaScale(photo(8, 8, 0), 3, 3).NRGBAAt(2, 2); c.A != 255 {
		t.Errorf("opaque -> alpha %d", c.A)
	}
	// Every source pixel counts once: a ratio that does not divide still covers the whole image.
	one := image.NewGray(image.Rect(0, 0, 7, 5))
	for i := range one.Pix {
		one.Pix[i] = 200
	}
	for y := 0; y < 3; y++ {
		for x := 0; x < 3; x++ {
			if c := areaScale(one, 3, 3).NRGBAAt(x, y); c.R != 200 {
				t.Fatalf("a flat 7x5 grey scaled to 3x3 has %v at (%d,%d)", c, x, y)
			}
		}
	}
}

func TestJPEGWalkSeesAnAdobeSegmentHiddenBehindExtraneousBytes(t *testing.T) {
	// Not parallel: allocation is measured process-wide.
	base := encodeJPEG(t, photo(4000, 3000, 20), 85)
	adobe0 := segment(0xEE, append([]byte("Adobe\x00\x64\x00\x00\x00\x00"), 0, 0)[:12])
	hidden := rawAfterSOI(base, append([]byte{0xFF, 0x00, 0x00, 0x12}, adobe0...))
	planes, _, _, ok := jpegDecodeBytes(hidden)
	if !ok {
		t.Fatal("refused")
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	if _, _, err := encodeThumb(hidden, 800); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got := int64(after.TotalAlloc - before.TotalAlloc); planes < got-(16<<20) {
		t.Errorf("counted %d bytes, the whole thumbnail allocated %d", planes, got)
	}
	if planes < 60_000_000 {
		t.Errorf("the hidden Adobe segment was missed: counted %d", planes)
	}
	// Things the walk cannot be sure of are refused: a second frame header, a marker Go does not take, a cut segment.
	for name, d := range map[string][]byte{
		"two SOFs":      rawAfterSOI(base, segment(0xC0, base[bytes.Index(base, []byte{0xFF, 0xC0})+4:][:15])),
		"DNL marker":    rawAfterSOI(base, segment(0xDC, []byte{0, 1})),
		"reserved 0x02": rawAfterSOI(base, segment(0x02, []byte{0, 1})),
		"cut segment":   rawAfterSOI(base, []byte{0xFF, 0xE1, 0xFF, 0xF0, 1, 2}),
		"short length":  rawAfterSOI(base, []byte{0xFF, 0xE1, 0x00, 0x01}),
	} {
		if _, _, _, ok := jpegDecodeBytes(d); ok {
			t.Errorf("%s was not refused", name)
		}
	}
}
