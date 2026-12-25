package conversations

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math"
	"sync"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/webp"
)

const (
	maxAttachmentBytes       = 20 << 20
	maxAttachmentsPerMessage = 10
	maxViewImageBytes        = 4 << 20
	maxViewImageEdge         = 2048
	maxViewImagePixels       = maxViewImageEdge * maxViewImageEdge
	maxDecodePixels          = 25_000_000
	maxDecodeMemoryBudget    = 256 << 20
	minDecodeMemoryCost      = 16 << 20
)

type decodeBudget struct {
	limit   int64
	mu      sync.Mutex
	used    int64
	changed chan struct{}
}

func (b *decodeBudget) acquire(ctx context.Context, cost int64) error {
	if cost <= 0 {
		cost = 1
	}
	if cost > b.limit {
		return errInvalidAttachment
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		b.mu.Lock()
		if b.used+cost <= b.limit {
			b.used += cost
			b.mu.Unlock()
			return nil
		}
		ch := b.changed
		if ch == nil {
			ch = make(chan struct{})
			b.changed = ch
		}
		b.mu.Unlock()

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

func (b *decodeBudget) release(cost int64) {
	if cost <= 0 {
		cost = 1
	}
	b.mu.Lock()
	b.used = max(0, b.used-cost)
	if b.changed != nil {
		close(b.changed)
		b.changed = nil
	}
	b.mu.Unlock()
}

// imageDecodeSlots 限制进程内同时解码与缩放图片的并发槽位上限（最多 2 张），
// 与 imageDecodeBudget 协同约束堆峰值（含 CatmullRom.Scale 中间缓冲）。
var imageDecodeSlots = make(chan struct{}, 2)

// imageDecodeBudget 按预估解码内存限制进程内同时解码与缩放图片的并发总量，防止多图并发上传造成内存峰值过高。
var imageDecodeBudget = &decodeBudget{limit: maxDecodeMemoryBudget}

func estimateDecodeMemory(cfg image.Config) int64 {
	bpp := int64(4)
	if cfg.ColorModel == color.RGBA64Model || cfg.ColorModel == color.NRGBA64Model {
		bpp = 8
	}
	return max(int64(cfg.Width)*int64(cfg.Height)*bpp, minDecodeMemoryCost)
}

type processedImage struct {
	originalMIME string
	viewMIME     string
	viewBytes    []byte
	width        int
	height       int
}

func detectImageMIME(data []byte) string {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "image/png"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return "image/jpeg"
	case len(data) >= 6 && (bytes.Equal(data[:6], []byte("GIF87a")) || bytes.Equal(data[:6], []byte("GIF89a"))):
		return "image/gif"
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp"
	default:
		return ""
	}
}

func decodeImageConfig(mime string, data []byte) (image.Config, error) {
	r := bytes.NewReader(data)
	switch mime {
	case "image/png":
		return png.DecodeConfig(r)
	case "image/jpeg":
		return jpeg.DecodeConfig(r)
	case "image/gif":
		return gif.DecodeConfig(r)
	case "image/webp":
		return webp.DecodeConfig(r)
	default:
		return image.Config{}, errInvalidAttachment
	}
}

func decodeImage(mime string, data []byte) (image.Image, error) {
	r := bytes.NewReader(data)
	switch mime {
	case "image/png":
		return png.Decode(r)
	case "image/jpeg":
		return jpeg.Decode(r)
	case "image/gif":
		// gif.Decode 仅解码首帧，统一将动图转为单帧静态图。
		return gif.Decode(r)
	case "image/webp":
		return webp.Decode(r)
	default:
		return nil, errInvalidAttachment
	}
}

func processImage(ctx context.Context, raw []byte) (processedImage, error) {
	if len(raw) == 0 {
		return processedImage{}, errInvalidAttachment
	}
	if len(raw) > maxAttachmentBytes {
		return processedImage{}, errAttachmentTooLarge
	}
	mime := detectImageMIME(raw)
	if mime == "" {
		return processedImage{}, errInvalidAttachment
	}
	cfg, err := decodeImageConfig(mime, raw)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxDecodePixels {
		return processedImage{}, errInvalidAttachment
	}
	if err := ctx.Err(); err != nil {
		return processedImage{}, err
	}
	select {
	case imageDecodeSlots <- struct{}{}:
		defer func() { <-imageDecodeSlots }()
	case <-ctx.Done():
		return processedImage{}, ctx.Err()
	}
	cost := estimateDecodeMemory(cfg)
	if err := imageDecodeBudget.acquire(ctx, cost); err != nil {
		return processedImage{}, err
	}
	defer imageDecodeBudget.release(cost)
	img, err := decodeImage(mime, raw)
	if err != nil {
		return processedImage{}, errInvalidAttachment
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 || int64(w)*int64(h) > maxDecodePixels {
		return processedImage{}, errInvalidAttachment
	}
	// 原图非 GIF 且已满足看图尺寸、像素和 4 MiB 上限时，直接复用原图字节。
	if mime != "image/gif" && w <= maxViewImageEdge && h <= maxViewImageEdge &&
		int64(w)*int64(h) <= maxViewImagePixels && len(raw) <= maxViewImageBytes {
		return processedImage{
			originalMIME: mime,
			viewMIME:     mime,
			viewBytes:    raw,
			width:        w,
			height:       h,
		}, nil
	}
	dstW, dstH := fitImageBounds(w, h)
	viewImg := img
	if dstW != w || dstH != h {
		viewImg = resizeImage(img, dstW, dstH)
	}
	viewMIME, viewBytes, err := encodeViewImage(viewImg)
	if err != nil {
		return processedImage{}, err
	}
	return processedImage{
		originalMIME: mime,
		viewMIME:     viewMIME,
		viewBytes:    viewBytes,
		width:        w,
		height:       h,
	}, nil
}

func fitImageBounds(w, h int) (int, int) {
	scale := 1.0
	if longest := max(w, h); longest > maxViewImageEdge {
		scale = min(scale, float64(maxViewImageEdge)/float64(longest))
	}
	if pixels := int64(w) * int64(h); pixels > maxViewImagePixels {
		scale = min(scale, math.Sqrt(float64(maxViewImagePixels)/float64(pixels)))
	}
	if scale >= 1.0 {
		return w, h
	}
	dstW := max(1, int(math.Floor(float64(w)*scale)))
	dstH := max(1, int(math.Floor(float64(h)*scale)))
	for int64(dstW)*int64(dstH) > maxViewImagePixels {
		if dstW >= dstH && dstW > 1 {
			dstW--
		} else if dstH > 1 {
			dstH--
		} else {
			break
		}
	}
	return dstW, dstH
}

func resizeImage(src image.Image, dstW, dstH int) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	return dst
}

func isOpaqueImage(img image.Image) bool {
	if o, ok := img.(interface{ Opaque() bool }); ok {
		return o.Opaque()
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0xffff {
				return false
			}
		}
	}
	return true
}

func flattenWhite(img image.Image) *image.RGBA {
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Over)
	return dst
}

func encodeViewImage(img image.Image) (string, []byte, error) {
	opaque := isOpaqueImage(img)
	if !opaque {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err == nil && buf.Len() <= maxViewImageBytes {
			return "image/png", buf.Bytes(), nil
		}
		img = flattenWhite(img)
	}
	qualities := []int{88, 80, 72, 62, 50}
	current := img
	for round := range 5 {
		for _, q := range qualities {
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, current, &jpeg.Options{Quality: q}); err == nil && buf.Len() <= maxViewImageBytes {
				return "image/jpeg", buf.Bytes(), nil
			}
		}
		b := current.Bounds()
		nextW := max(1, b.Dx()*4/5)
		nextH := max(1, b.Dy()*4/5)
		if round == 4 || (nextW == b.Dx() && nextH == b.Dy()) {
			break
		}
		current = resizeImage(current, nextW, nextH)
	}
	return "", nil, errInvalidAttachment
}
