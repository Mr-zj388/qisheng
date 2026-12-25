package conversations

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"testing"
	"time"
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

	gotPNG, err := processImage(t.Context(), pngBuf.Bytes())
	if err != nil {
		t.Fatalf("处理合法 PNG 失败: %v", err)
	}
	if gotPNG.originalMIME != "image/png" || gotPNG.viewMIME != "image/png" || !bytes.Equal(gotPNG.viewBytes, pngBuf.Bytes()) {
		t.Fatalf("小 PNG 应复用原图，got mime=%s viewMIME=%s", gotPNG.originalMIME, gotPNG.viewMIME)
	}
	if gotPNG.width != 120 || gotPNG.height != 80 {
		t.Fatalf("尺寸不符: %dx%d", gotPNG.width, gotPNG.height)
	}

	gotJPEG, err := processImage(t.Context(), jpegBuf.Bytes())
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

	got, err := processImage(t.Context(), buf.Bytes())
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

	got, err := processImage(t.Context(), buf.Bytes())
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
	ctx := t.Context()
	if _, err := processImage(ctx, []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)); !errors.Is(err, errInvalidAttachment) {
		t.Fatalf("SVG 应被拒绝，got %v", err)
	}
	if _, err := processImage(ctx, []byte("not an image")); !errors.Is(err, errInvalidAttachment) {
		t.Fatalf("纯文本应被拒绝，got %v", err)
	}
	// 损坏的 PNG 头
	if _, err := processImage(ctx, []byte("\x89PNG\r\n\x1a\ncorrupt")); !errors.Is(err, errInvalidAttachment) {
		t.Fatalf("损坏 PNG 应被拒绝，got %v", err)
	}
	// 超过 20 MiB
	oversized := make([]byte, maxAttachmentBytes+1)
	copy(oversized, "\x89PNG\r\n\x1a\n")
	if _, err := processImage(ctx, oversized); !errors.Is(err, errAttachmentTooLarge) {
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
	if _, err := processImage(ctx, bomb.Bytes()); !errors.Is(err, errInvalidAttachment) {
		t.Fatalf("图片炸弹应被拒绝，got %v", err)
	}
}

func TestProcessImageRejectsOverMaxDecodePixels(t *testing.T) {
	// 5001x5000 = 25,005,000 像素，超过 25 MP 解码上限；使用真实合法 PNG 以验证确实由像素上限拒绝而非解码损坏。
	img := image.NewGray(image.Rect(0, 0, 5001, 5000))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if _, err := processImage(t.Context(), buf.Bytes()); !errors.Is(err, errInvalidAttachment) {
		t.Fatalf("超过 25 MP 的图片应返回 errInvalidAttachment (422)，got %v", err)
	}
}

func TestProcessImageRespectsContextCancelWhenBudgetFull(t *testing.T) {
	smallPNG := makeTestPNG(t, 16, 16, false)

	// 占满全部解码内存预算。
	if err := imageDecodeBudget.acquire(t.Context(), maxDecodeMemoryBudget); err != nil {
		t.Fatalf("占用解码预算失败: %v", err)
	}
	released := false
	defer func() {
		if !released {
			imageDecodeBudget.release(maxDecodeMemoryBudget)
		}
	}()

	// 1. 已取消的 ctx 必须立即返回 context.Canceled，不得阻塞。
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	done := make(chan error, 1)
	go func() {
		_, err := processImage(canceledCtx, smallPNG)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("已取消 ctx 应返回 context.Canceled，got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("已取消 ctx 在解码预算占满时发生阻塞")
	}

	// 2. 排队等待中的 ctx 在取消后必须立即退出。
	waitCtx, cancelWait := context.WithCancel(t.Context())
	waitDone := make(chan error, 1)
	go func() {
		_, err := processImage(waitCtx, smallPNG)
		waitDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancelWait()
	select {
	case err := <-waitDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("排队中取消 ctx 应返回 context.Canceled，got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("排队中取消 ctx 后仍阻塞")
	}

	// 3. 释放预算后可正常处理。
	imageDecodeBudget.release(maxDecodeMemoryBudget)
	released = true
	if _, err := processImage(t.Context(), smallPNG); err != nil {
		t.Fatalf("释放预算后应正常处理，got %v", err)
	}

	// 4. 两张 25 MP 16 位图的预估内存之和必须超过预算上限，防止并发解码逼近 GiB。
	cost16 := estimateDecodeMemory(image.Config{Width: 5000, Height: 5000, ColorModel: color.NRGBA64Model})
	if cost16 > maxDecodeMemoryBudget {
		t.Fatalf("单张 25 MP 16 位图预估内存(%d)不应超过预算(%d)", cost16, maxDecodeMemoryBudget)
	}
	if cost16*2 <= maxDecodeMemoryBudget {
		t.Fatalf("两张 25 MP 16 位图不应允许并发解码: 2*%d <= %d", cost16, maxDecodeMemoryBudget)
	}
}

func TestProcessImageLimitsConcurrencyToTwoSlotsAndCancels(t *testing.T) {
	if cap(imageDecodeSlots) != 2 {
		t.Fatalf("并发解码槽位上限应为 2，实际 %d", cap(imageDecodeSlots))
	}
	smallPNG := makeTestPNG(t, 16, 16, false)

	// 占满 2 个并发槽位，确保第 3 个请求被阻塞并在 ctx 取消时立即返回。
	imageDecodeSlots <- struct{}{}
	imageDecodeSlots <- struct{}{}
	held := 2
	defer func() {
		for held > 0 {
			<-imageDecodeSlots
			held--
		}
	}()

	// 1. 已取消的 ctx 立即返回 context.Canceled，不得阻塞或误占槽位。
	canceledCtx, cancelNow := context.WithCancel(t.Context())
	cancelNow()
	if _, err := processImage(canceledCtx, smallPNG); !errors.Is(err, context.Canceled) {
		t.Fatalf("槽位已满且 ctx 已取消时应立即返回 context.Canceled，got %v", err)
	}

	// 2. 排队等待槽位的第 3 个请求被阻塞，取消 ctx 后立即退出。
	waitCtx, cancelWait := context.WithCancel(t.Context())
	waitDone := make(chan error, 1)
	go func() {
		_, err := processImage(waitCtx, smallPNG)
		waitDone <- err
	}()
	select {
	case err := <-waitDone:
		t.Fatalf("2 个槽位已满时第 3 个请求不应提前返回，got %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	cancelWait()
	select {
	case err := <-waitDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("排队等待槽位期间取消 ctx 应返回 context.Canceled，got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("排队等待槽位取消 ctx 后仍阻塞")
	}

	// 3. 释放 1 个槽位后（仅占 1 个），第 2 个并发解码可正常通过。
	<-imageDecodeSlots
	held--
	if _, err := processImage(t.Context(), smallPNG); err != nil {
		t.Fatalf("释放 1 个槽位后第 2 个并发解码应成功，got %v", err)
	}
}
