package server

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// Thumbnails of project images (IMM-2852). The thread draws a message's
// image attachments through GET .../files/thumb, a bounded JPEG (PNG when the
// picture has transparency) instead of the original, so a thread of phone
// photos costs tens of kilobytes each and not megabytes. The tap still opens
// the original (the content route).
//
// Authorization is the content route's: the same ProjectFiles: Read in the
// project, checked by the guard before the handler runs, and the file is
// opened through the same broker call (openFile's Content read) before
// anything else, so a path the broker refuses (a `..` segment, another
// project's folder, a missing file) is refused here with the same status. The
// answer carries the same nosniff and sandbox CSP as streamFile.
//
// The cache never sits in front of that open. Every request asks the broker
// for the file and takes its Last-Modified and size from the answer; the
// cache is only consulted after that, keyed by project, path, those two
// values and the width. A file that is replaced (a new Last-Modified or size)
// or moved (a new path) therefore asks for a different key, and a file that is
// gone, or a caller who may not read it, never reaches the cache at all.

const (
	// ProjectFileThumbPath is GET .../files/thumb.
	ProjectFileThumbPath = ProjectFilesPath + "/thumb"

	// maxThumbSourceBytes is the largest original that is decoded: the
	// attachment cap (maxAttachmentBytes), so every image a message can hold is
	// within it. A bigger file is 413 and the client keeps the original.
	maxThumbSourceBytes = maxAttachmentBytes
	// The decode caps, read from the header before any pixel is decoded and
	// sized to the API pod's 256 MiB memory limit (charts/huddle/templates/api.yaml).
	// Pixels: 6M for a PNG, GIF or WebP (4 bytes a pixel, 8 for a 16-bit PNG:
	// 48 MiB worst) and 16M for a JPEG. A JPEG is also held to a byte budget
	// worked out from its frame header (jpegDecodeBytes): the image planes
	// plus, for a progressive one, the coefficient buffers Go allocates before
	// it reads a scan (4 bytes a pixel a full-resolution component). A 12
	// megapixel baseline 4:2:0 phone photo is 18 MiB and is thumbnailed; a 12
	// megapixel progressive one is 90 MiB and is refused (422, the client keeps
	// the original). One decode runs at a time, so the route holds at most
	// 64 MiB (JPEG) + 20 MiB source + 32 MiB cache + about 8 MiB scaled and
	// encoded output, about 124 MiB.
	maxThumbJPEGBytes   = 64 << 20
	maxThumbPixelsJPEG  = 16_000_000
	maxThumbPixelsOther = 6_000_000
	// thumbSlots is how many decodes run at once, per API process.
	thumbSlots = 1
	// thumbWaiters is how many requests may wait for the slot; the next is 503 at once.
	thumbWaiters = 8
	// thumbFailTTL is how long a decode failure is remembered.
	thumbFailTTL = time.Minute
	// thumbTimeout bounds the wait for a decode slot and the decode itself.
	thumbTimeout = 15 * time.Second
	// thumbCacheBytes is the most the cache holds, per API process.
	thumbCacheBytes = 32 << 20
	// thumbJPEGQuality is the quality of a JPEG thumbnail.
	thumbJPEGQuality = 80
)

// ThumbInput is the request of GET .../files/thumb.
type ThumbInput struct {
	ProjectID   string `path:"projectID" doc:"The project's id or its slug."`
	Path        string `query:"path" doc:"The image, relative to the project's folder, with no leading or trailing slash."`
	W           int    `query:"w" required:"false" default:"800" minimum:"16" maximum:"800" doc:"The longest side of the thumbnail in pixels, rounded up to 200, 400 or 800 (so at most three variants of a file exist); an image smaller than that is not enlarged."`
	IfNoneMatch string `header:"If-None-Match" required:"false" doc:"The ETag of an earlier answer: while the image is unchanged the answer is 304 with no body."`
}

// thumbCache is a size-bounded least-recently-used cache of encoded
// thumbnails, held in the API process's memory. It is a cache and not a store:
// a restart, or a second API replica, starts empty and re-encodes.
type thumbCache struct {
	mu    sync.Mutex
	max   int
	size  int
	order *list.List // front is the most recently used
	byKey map[string]*list.Element
}

type thumbEntry struct {
	key         string
	contentType string
	body        []byte
	// fail, until: a decode failure remembered until then (no body).
	fail  *thumbError
	until time.Time
}

func newThumbCache(max int) *thumbCache {
	return &thumbCache{max: max, order: list.New(), byKey: map[string]*list.Element{}}
}

func (c *thumbCache) get(key string) (thumbEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.byKey[key]
	if !ok {
		return thumbEntry{}, false
	}
	t := *e.Value.(*thumbEntry)
	if t.fail != nil && time.Now().After(t.until) {
		c.remove(e)
		return thumbEntry{}, false
	}
	c.order.MoveToFront(e)
	return t, true
}

// thumbEntryOverhead is what an entry costs besides its body (the key, the
// list element, the map slot): counted so entries with no body, the remembered
// failures, are bounded by the cache's size like any other.
const thumbEntryOverhead = 256

func (t *thumbEntry) cost() int { return len(t.body) + len(t.key) + thumbEntryOverhead }

func (c *thumbCache) remove(e *list.Element) {
	t := e.Value.(*thumbEntry)
	c.size -= t.cost()
	delete(c.byKey, t.key)
	c.order.Remove(e)
}

// put stores t, then drops the least recently used entries until the cache is
// within its bound, and any remembered failure that has expired at the cold
// end. An entry larger than the whole cache is not kept.
func (c *thumbCache) put(t thumbEntry) {
	if t.cost() > c.max {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.byKey[t.key]; ok {
		c.remove(old)
	}
	c.byKey[t.key] = c.order.PushFront(&t)
	c.size += t.cost()
	now := time.Now()
	for last := c.order.Back(); last != nil; last = c.order.Back() {
		old := last.Value.(*thumbEntry)
		if c.size <= c.max && !(old.fail != nil && now.After(old.until)) {
			break
		}
		c.remove(last)
	}
}

// thumbMedia are the types a thumbnail is made from, decided by the bytes: the
// broker's own media type comes from the file's extension first, so a file
// named logo.png that holds SVG would be an image/png there. SVG, AVIF and
// everything else are not in it.
var thumbMedia = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// thumbKey is the cache key and, hashed, the ETag.
func thumbKey(project, p, lastModified string, size int64, w int) string {
	return strings.Join([]string{project, p, lastModified, strconv.FormatInt(size, 10), strconv.Itoa(w)}, "\x00")
}

func thumbETag(key string) string {
	sum := sha256.Sum256([]byte(key))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// thumbWidth is w rounded up to one of three sizes, so the cache and the CPU
// see at most three variants of a file however w is spelled.
func thumbWidth(w int) int {
	switch {
	case w <= 200:
		return 200
	case w <= 400:
		return 400
	}
	return 800
}

// ThumbFile is GET .../files/thumb.
func (a *ProjectFilesAPI) ThumbFile(ctx context.Context, in *ThumbInput) (*huma.StreamResponse, error) {
	r, err := a.readerOrUnavailable()
	if err != nil {
		return nil, err
	}
	if in.Path == "" {
		return nil, huma.Error400BadRequest("path must name a file")
	}
	w := thumbWidth(in.W) // in.W has the schema's default (800) and bounds (16 to 800) applied
	// The same read as the content route's, whole file: the broker confines
	// the path to the project's folder and answers 400/404/422 as it does there.
	c, err := r.Content(ctx, in.ProjectID, in.Path, brokerclient.ReadOptions{})
	if err != nil {
		return nil, a.brokerError(ctx, "read project file", err)
	}
	defer c.Body.Close()
	if c.Size > maxThumbSourceBytes {
		return nil, huma.NewError(http.StatusRequestEntityTooLarge, "the image is too large to thumbnail")
	}
	key := thumbKey(in.ProjectID, in.Path, c.Header.Get("Last-Modified"), c.Size, w)
	etag := thumbETag(key)
	if hit, ok := a.thumbs().get(key); ok {
		if hit.fail != nil {
			return nil, huma.NewError(hit.fail.status, hit.fail.msg)
		}
		return thumbResponse(hit, etag, in.IfNoneMatch), nil
	}
	if in.IfNoneMatch == etag {
		// The browser holds the thumbnail of exactly this file: the key above
		// is that file's identity, so it is answered without encoding it again.
		return thumbResponse(thumbEntry{}, etag, in.IfNoneMatch), nil
	}
	// A slot before the bytes: a request that waits holds no buffer.
	wait := a.thumbWait
	if wait == 0 {
		wait = thumbTimeout
	}
	sctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	release, err := a.acquireThumbSlot(sctx)
	if err != nil {
		var te *thumbError
		if errors.As(err, &te) {
			return nil, huma.NewError(te.status, te.msg)
		}
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(c.Body, maxThumbSourceBytes+1))
	if err != nil {
		release()
		return nil, a.brokerError(ctx, "read project file", err)
	}
	if len(data) > maxThumbSourceBytes {
		release()
		return nil, huma.NewError(http.StatusRequestEntityTooLarge, "the image is too large to thumbnail")
	}
	body, contentType, err := a.makeThumb(sctx, data, w, release)
	if err != nil {
		var te *thumbError
		if errors.As(err, &te) {
			if te.status == http.StatusUnprocessableEntity || te.status == http.StatusGatewayTimeout {
				// A file that does not decode, or takes over the limit to, will not do better a second
				// later: remember it briefly, so a slow file cannot hold the one slot on every request.
				a.thumbs().put(thumbEntry{key: key, fail: te, until: time.Now().Add(thumbFailTTL)})
			}
			return nil, huma.NewError(te.status, te.msg)
		}
		a.log.Warn("thumbnail failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return nil, huma.Error500InternalServerError("the thumbnail could not be made")
	}
	t := thumbEntry{key: key, contentType: contentType, body: body}
	a.thumbs().put(t)
	return thumbResponse(t, etag, in.IfNoneMatch), nil
}

// acquireThumbSlot takes a decode slot. At most thumbWaiters requests wait for
// one (any more are 503 at once), and a wait ends with ctx (503). The returned
// function gives the slot back; call it exactly once.
func (a *ProjectFilesAPI) acquireThumbSlot(ctx context.Context) (func(), error) {
	a.thumbs()
	if a.thumbQueued.Add(1) > thumbWaiters {
		a.thumbQueued.Add(-1)
		return nil, &thumbError{http.StatusServiceUnavailable, "thumbnails are busy; try again"}
	}
	defer a.thumbQueued.Add(-1)
	select {
	case a.thumbSem <- struct{}{}:
		return func() { <-a.thumbSem }, nil
	case <-ctx.Done():
		return nil, &thumbError{http.StatusServiceUnavailable, "thumbnails are busy; try again"}
	}
}

func thumbResponse(t thumbEntry, etag, ifNoneMatch string) *huma.StreamResponse {
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		// The headers of streamFile: nosniff, the sandbox CSP, private caching.
		hctx.SetHeader("X-Content-Type-Options", "nosniff")
		hctx.SetHeader("Content-Security-Policy", fileCSP)
		hctx.SetHeader("Cache-Control", "private, no-cache")
		hctx.SetHeader("ETag", etag)
		if ifNoneMatch == etag {
			hctx.SetStatus(http.StatusNotModified)
			return
		}
		hctx.SetHeader("Content-Type", t.contentType)
		hctx.SetHeader("Content-Disposition", "inline")
		hctx.SetHeader("Content-Length", strconv.Itoa(len(t.body)))
		hctx.SetStatus(http.StatusOK)
		_, _ = hctx.BodyWriter().Write(t.body)
	}}
}

// thumbs is the cache, made on first use.
func (a *ProjectFilesAPI) thumbs() *thumbCache {
	a.thumbOnce.Do(func() {
		if a.thumbCache == nil {
			a.thumbCache = newThumbCache(thumbCacheBytes)
		}
		a.thumbSem = make(chan struct{}, thumbSlots)
	})
	return a.thumbCache
}

// thumbError is a refusal with the status the client sees.
type thumbError struct {
	status int
	msg    string
}

func (e *thumbError) Error() string { return e.msg }

// checkThumbSource reads the type and the dimensions from the header of data
// and refuses what it will not decode, before a pixel is: not a PNG, JPEG,
// GIF or WebP by its bytes (415, SVG included), not an image its header
// describes (422), or more pixels than the format's cap (422). For a WebP the
// frame headers are read too, not only the canvas (webpFrames).
func checkThumbSource(data []byte) (image.Config, error) {
	cfg, t, ok := imageHeader(data)
	if !ok {
		if !thumbMedia[sniffMediaType(headOf(data))] {
			return image.Config{}, &thumbError{http.StatusUnsupportedMediaType, "only PNG, JPEG, GIF and WebP images are thumbnailed"}
		}
		return image.Config{}, &thumbError{http.StatusUnprocessableEntity, "the image's header cannot be read"}
	}
	limit := int64(maxThumbPixelsOther)
	if t == "image/jpeg" {
		limit = maxThumbPixelsJPEG
	}
	if int64(cfg.Width)*int64(cfg.Height) > limit {
		return image.Config{}, &thumbError{http.StatusUnprocessableEntity, fmt.Sprintf("the image has more than %d pixels", limit)}
	}
	if t == "image/jpeg" {
		planes, coef, _, ok := jpegDecodeBytes(data)
		if !ok {
			return image.Config{}, &thumbError{http.StatusUnprocessableEntity, "the JPEG's frame header cannot be used"}
		}
		if planes+coef > maxThumbJPEGBytes {
			return image.Config{}, &thumbError{http.StatusUnprocessableEntity, fmt.Sprintf("the JPEG would need more than %d bytes to decode", maxThumbJPEGBytes)}
		}
	}
	return cfg, nil
}

// makeThumb decodes data (the caller holds a slot, which release gives back
// when the decode ends, not when this returns) and returns it scaled to at
// most w on its longest side, upright, as JPEG (PNG when it has
// transparency). The decode runs in its own goroutine and is abandoned (504)
// when ctx ends; the goroutine still ends when the decode does, and holds its
// slot until then, so abandoned decodes cannot pile up past the slots.
func (a *ProjectFilesAPI) makeThumb(ctx context.Context, data []byte, w int, release func()) ([]byte, string, error) {
	if _, err := checkThumbSource(data); err != nil {
		release()
		return nil, "", err
	}
	type result struct {
		body        []byte
		contentType string
		err         error
	}
	done := make(chan result, 1)
	go func() {
		defer release()
		defer func() {
			if p := recover(); p != nil {
				done <- result{err: fmt.Errorf("thumbnail panic: %v", p)}
			}
		}()
		encode := encodeThumb
		if a.thumbEncode != nil {
			encode = a.thumbEncode
		}
		body, ct, err := encode(data, w)
		done <- result{body, ct, err}
	}()
	select {
	case res := <-done:
		return res.body, res.contentType, res.err
	case <-ctx.Done():
		return nil, "", &thumbError{http.StatusGatewayTimeout, "the thumbnail took too long"}
	}
}

// encodeThumb is the decode, the scale, the turn upright and the encode.
func encodeThumb(data []byte, w int) ([]byte, string, error) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", &thumbError{http.StatusUnprocessableEntity, "the image cannot be decoded"}
	}
	sb := src.Bounds()
	tw, th := sb.Dx(), sb.Dy()
	if m := max(tw, th); m > w {
		tw, th = max(1, tw*w/m), max(1, th*w/m)
	}
	dst := areaScale(src, tw, th)
	out := orient(dst, jpegOrientation(data))
	var buf bytes.Buffer
	if out.Opaque() {
		if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: thumbJPEGQuality}); err != nil {
			return nil, "", err
		}
		return buf.Bytes(), "image/jpeg", nil
	}
	if err := png.Encode(&buf, out); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), "image/png", nil
}
