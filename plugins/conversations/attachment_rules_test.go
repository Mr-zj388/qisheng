package conversations

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"testing"
)

func TestProcessImageValidFormatsAndFastPath(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 120, 80))
	for y := range 80 {
		for x := range 120 {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 180, A: 255})
		}
	}
	var pngBuf, jpegBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&jpegBuf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}

	gotPNG, err := processImage(pngBuf.Bytes())
	if err != nil {
		t.Fatalf("处理合法 PNG 失败: %v", err)
	}
	if gotPNG.originalMIME != "image/png" || gotPNG.viewMIME != "image/png" || !bytes.Equal(gotPNG.viewBytes, pngBuf.Bytes()) {
		t.Fatalf("小 PNG 应复用原图，got mime=%s viewMIME=%s", gotPNG.originalMIME, gotPNG.viewMIME)
	}
	if gotPNG.width != 120 || gotPNG.height != 80 {
		t.Fatalf("尺寸不符: %dx%d", gotPNG.width, gotPNG.height)
	}

	gotJPEG, err := processImage(jpegBuf.Bytes())
	if err != nil {
		t.Fatalf("处理合法 JPEG 失败: %v", err)
	}
	if gotJPEG.originalMIME != "image/jpeg" || gotJPEG.viewMIME != "image/jpeg" || !bytes.Equal(gotJPEG.viewBytes, jpegBuf.Bytes()) {
		t.Fatalf("小 JPEG 应复用原图")
	}
}

func TestProcessImageAnimatedGIFToSingleFrame(t *testing.T) {
	palette := color.Palette{color.RGBA{R: 255, A: 255}, color.RGBA{G: 255, A: 255}}
	frame1 := image.NewPaletted(image.Rect(0, 0, 32, 24), palette)
	frame2 := image.NewPaletted(image.Rect(0, 0, 32, 24), palette)
	for i := range frame2.Pix {
		frame2.Pix[i] = 1
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{
		Image: []*image.Paletted{frame1, frame2},
		Delay: []int{10, 10},
	}); err != nil {
		t.Fatal(err)
	}

	got, err := processImage(buf.Bytes())
	if err != nil {
		t.Fatalf("处理 GIF 动图失败: %v", err)
	}
	if got.originalMIME != "image/gif" {
		t.Fatalf("原图 MIME 应为 image/gif，got %s", got.originalMIME)
	}
	if got.viewMIME != "image/png" && got.viewMIME != "image/jpeg" {
		t.Fatalf("GIF 看图副本应转为静态图，got %s", got.viewMIME)
	}
	if len(got.viewBytes) == 0 || len(got.viewBytes) > maxViewImageBytes {
		t.Fatalf("GIF 看图副本大小非法: %d", len(got.viewBytes))
	}
	if _, _, err := image.Decode(bytes.NewReader(got.viewBytes)); err != nil {
		t.Fatalf("GIF 看图副本无法解码: %v", err)
	}
}

func TestProcessImageResizeAndCompressOver4MiB(t *testing.T) {
	// 构造 > 4 MiB 且超长边的未压缩噪点 PNG。
	const w, h = 2400, 1200
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = uint8(rng.Uint32())
		img.Pix[i+1] = uint8(rng.Uint32())
		img.Pix[i+2] = uint8(rng.Uint32())
		img.Pix[i+3] = 255
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if buf.Len() <= maxViewImageBytes {
		t.Fatalf("测试夹具应大于 4 MiB，实际 %d", buf.Len())
	}

	got, err := processImage(buf.Bytes())
	if err != nil {
		t.Fatalf("缩放压缩大图失败: %v", err)
	}
	if len(got.viewBytes) > maxViewImageBytes {
		t.Fatalf("看图副本超过 4 MiB: %d", len(got.viewBytes))
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(got.viewBytes))
	if err != nil {
		t.Fatalf("看图副本解码配置失败: %v", err)
	}
	if cfg.Width > maxViewImageEdge || cfg.Height > maxViewImageEdge || int64(cfg.Width)*int64(cfg.Height) > maxViewImagePixels {
		t.Fatalf("看图副本尺寸越限: %dx%d", cfg.Width, cfg.Height)
	}
	if cfg.Width != maxViewImageEdge || cfg.Height != 1024 {
		t.Fatalf("看图副本应等比缩放到 2048x1024，实际 %dx%d", cfg.Width, cfg.Height)
	}
}

func TestProcessImageRejectsInvalidAndOversized(t *testing.T) {
	if _, err := processImage([]byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)); !errors.Is(err, errInvalidAttachment) {
		t.Fatalf("SVG 应被拒绝，got %v", err)
	}
	if _, err := processImage([]byte("not an image")); !errors.Is(err, errInvalidAttachment) {
		t.Fatalf("纯文本应被拒绝，got %v", err)
	}
	// 损坏的 PNG 头
	if _, err := processImage([]byte("\x89PNG\r\n\x1a\ncorrupt")); !errors.Is(err, errInvalidAttachment) {
		t.Fatalf("损坏 PNG 应被拒绝，got %v", err)
	}
	// 超过 20 MiB
	oversized := make([]byte, maxAttachmentBytes+1)
	copy(oversized, "\x89PNG\r\n\x1a\n")
	if _, err := processImage(oversized); !errors.Is(err, errAttachmentTooLarge) {
		t.Fatalf("超过 20 MiB 应返回 errAttachmentTooLarge，got %v", err)
	}
	// 图片炸弹：合法 PNG IHDR 声明 20000x20000 = 4亿像素
	var bomb bytes.Buffer
	bomb.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], 20000)
	binary.BigEndian.PutUint32(ihdr[4:8], 20000)
	ihdr[8] = 8
	ihdr[9] = 2
	_ = binary.Write(&bomb, binary.BigEndian, uint32(len(ihdr)))
	bomb.WriteString("IHDR")
	bomb.Write(ihdr)
	bomb.Write([]byte{0, 0, 0, 0})
	if _, err := processImage(bomb.Bytes()); !errors.Is(err, errInvalidAttachment) {
		t.Fatalf("图片炸弹应被拒绝，got %v", err)
	}
}
