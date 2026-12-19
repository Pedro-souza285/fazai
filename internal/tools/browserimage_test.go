package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/nathabonfim59/fazai/internal/mcp"
)

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.SetRGBA(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func testJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.SetRGBA(0, 0, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func screenshotResult(t *testing.T, text string, data []byte, mime string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]string{
		"text":     text,
		"data":     base64.StdEncoding.EncodeToString(data),
		"mimeType": mime,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func decodeImageBlock(t *testing.T, res mcp.CallResult) image.Config {
	t.Helper()
	if len(res.Content) != 2 {
		t.Fatalf("content blocks = %d, want 2", len(res.Content))
	}
	if res.Content[0].Type != "text" || res.Content[1].Type != "image" {
		t.Fatalf("content types = %q, %q; want text, image", res.Content[0].Type, res.Content[1].Type)
	}
	if res.Content[1].MimeType != "image/png" {
		t.Fatalf("image mime = %q, want image/png", res.Content[1].MimeType)
	}
	raw, err := base64.StdEncoding.DecodeString(res.Content[1].Data)
	if err != nil {
		t.Fatalf("decode image block base64: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode output image config: %v", err)
	}
	if format != "png" {
		t.Fatalf("output image format = %q, want png", format)
	}
	return cfg
}

func TestBrowserImagePNGTextAndNotice(t *testing.T) {
	res, err := browserImageResult(context.Background(), screenshotResult(t, "Captured screenshot of tab 3", testPNG(t, 40, 20), "image/png"))
	if err != nil {
		t.Fatalf("browserImageResult: %v", err)
	}
	text := res.Content[0].Text
	for _, want := range []string{
		"Captured screenshot of tab 3",
		"browser tab",
		"not desktop coordinates",
		"pointer tools",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text block lacks %q: %q", want, text)
		}
	}
	cfg := decodeImageBlock(t, res)
	if cfg.Width != 40 || cfg.Height != 20 {
		t.Fatalf("output dimensions = %dx%d, want 40x20", cfg.Width, cfg.Height)
	}
}

func TestBrowserImageJPEGConvertedToPNG(t *testing.T) {
	res, err := browserImageResult(context.Background(), screenshotResult(t, "Captured screenshot", testJPEG(t, 32, 16), "image/jpeg"))
	if err != nil {
		t.Fatalf("browserImageResult jpeg: %v", err)
	}
	cfg := decodeImageBlock(t, res)
	if cfg.Width != 32 || cfg.Height != 16 {
		t.Fatalf("output dimensions = %dx%d, want 32x16", cfg.Width, cfg.Height)
	}
}

func TestBrowserImageScalesLongEdge(t *testing.T) {
	cases := []struct {
		w, h         int
		wantW, wantH int
	}{
		{1400, 700, 1280, 640},
		{700, 1400, 640, 1280},
		{1280, 1280, 1280, 1280},
	}
	for _, tc := range cases {
		res, err := browserImageResult(context.Background(), screenshotResult(t, "Captured screenshot", testPNG(t, tc.w, tc.h), "image/png"))
		if err != nil {
			t.Fatalf("%dx%d: %v", tc.w, tc.h, err)
		}
		cfg := decodeImageBlock(t, res)
		if cfg.Width != tc.wantW || cfg.Height != tc.wantH {
			t.Errorf("%dx%d scaled to %dx%d, want %dx%d", tc.w, tc.h, cfg.Width, cfg.Height, tc.wantW, tc.wantH)
		}
	}
}

// pngHeader returns a minimal PNG containing only a valid IHDR chunk: enough for DecodeConfig,
// but with no pixel data, so a late rejection proves the bound ran before Decode.
func pngHeader(w, h uint32) []byte {
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 6 // RGBA
	ihdr[10] = 0
	ihdr[11] = 0
	ihdr[12] = 0
	var out bytes.Buffer
	out.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	var length [4]byte
	binary.BigEndian.PutUint32(length[:], uint32(len(ihdr)))
	out.Write(length[:])
	typeAndData := append([]byte("IHDR"), ihdr...)
	out.Write(typeAndData)
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.ChecksumIEEE(typeAndData))
	out.Write(crc[:])
	return out.Bytes()
}

func TestBrowserImageRejectsDecompressionBoundsBeforeDecode(t *testing.T) {
	pngBytes := pngHeader(20000, 10)
	raw, _ := json.Marshal(map[string]string{
		"text":     "Captured",
		"data":     base64.StdEncoding.EncodeToString(pngBytes),
		"mimeType": "image/png",
	})
	_, err := browserImageResult(context.Background(), raw)
	if err == nil || !strings.Contains(err.Error(), "exceed") {
		t.Fatalf("huge width error = %v, want dimension limit rejection", err)
	}

	for _, dims := range [][2]uint32{{8000, 6000}, {16384, 16384}} {
		pngBytes := pngHeader(dims[0], dims[1])
		raw, _ := json.Marshal(map[string]string{
			"text":     "Captured",
			"data":     base64.StdEncoding.EncodeToString(pngBytes),
			"mimeType": "image/png",
		})
		_, err := browserImageResult(context.Background(), raw)
		if err == nil || !strings.Contains(err.Error(), "pixel limit") {
			t.Fatalf("%dx%d error = %v, want pixel limit rejection before decode", dims[0], dims[1], err)
		}
		if strings.Contains(err.Error(), "decoded") {
			t.Fatalf("%dx%d reached Decode instead of the pixel bound: %v", dims[0], dims[1], err)
		}
	}
}

func TestBrowserImageRejectsMalformedAndOversize(t *testing.T) {
	validPNG := testPNG(t, 8, 8)
	validJPEG := testJPEG(t, 8, 8)
	validData := base64.StdEncoding.EncodeToString(validPNG)
	validText := "Captured"

	tooLongBase64 := strings.Repeat("A", base64.StdEncoding.EncodedLen(maxBrowserImageBytes)+4)
	tooLongText := strings.Repeat("t", maxBrowserImageText+1)

	raws := []struct {
		name string
		raw  json.RawMessage
	}{
		{"empty", nil},
		{"not object", json.RawMessage(`[]`)},
		{"null", json.RawMessage(`null`)},
		{"missing text", mustRaw(t, map[string]any{"data": validData, "mimeType": "image/png"})},
		{"null text", mustRaw(t, map[string]any{"text": nil, "data": validData, "mimeType": "image/png"})},
		{"empty text", mustRaw(t, map[string]any{"text": "", "data": validData, "mimeType": "image/png"})},
		{"text too long", mustRaw(t, map[string]any{"text": tooLongText, "data": validData, "mimeType": "image/png"})},
		{"missing data", mustRaw(t, map[string]any{"text": validText, "mimeType": "image/png"})},
		{"empty data", mustRaw(t, map[string]any{"text": validText, "data": "", "mimeType": "image/png"})},
		{"missing mime", mustRaw(t, map[string]any{"text": validText, "data": validData})},
		{"gif mime", mustRaw(t, map[string]any{"text": validText, "data": validData, "mimeType": "image/gif"})},
		{"uppercase mime", mustRaw(t, map[string]any{"text": validText, "data": validData, "mimeType": "image/PNG"})},
		{"bad base64 chars", mustRaw(t, map[string]any{"text": validText, "data": "!!!not-base64!!!", "mimeType": "image/png"})},
		{"base64 newline", mustRaw(t, map[string]any{"text": validText, "data": validData[:8] + "\n" + validData[8:], "mimeType": "image/png"})},
		{"base64 bad padding", mustRaw(t, map[string]any{"text": validText, "data": validData[:len(validData)-1], "mimeType": "image/png"})},
		{"png marked jpeg", mustRaw(t, map[string]any{"text": validText, "data": validData, "mimeType": "image/jpeg"})},
		{"jpeg marked png", mustRaw(t, map[string]any{"text": validText, "data": base64.StdEncoding.EncodeToString(validJPEG), "mimeType": "image/png"})},
		{"corrupt png", mustRaw(t, map[string]any{"text": validText, "data": base64.StdEncoding.EncodeToString([]byte("not a png")), "mimeType": "image/png"})},
		{"oversize base64", mustRaw(t, map[string]any{"text": validText, "data": tooLongBase64, "mimeType": "image/png"})},
		{"oversize raw", json.RawMessage(`{"text":"x","data":"` + strings.Repeat("A", maxBrowserImageRaw) + `","mimeType":"image/png"}`)},
	}
	for _, tc := range raws {
		t.Run(tc.name, func(t *testing.T) {
			if res, err := browserImageResult(context.Background(), tc.raw); err == nil {
				t.Fatalf("accepted malformed screenshot: %+v", res)
			}
		})
	}
}

func TestBrowserImageRefusesCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw := screenshotResult(t, "Captured", testPNG(t, 8, 8), "image/png")
	if _, err := browserImageResult(ctx, raw); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled context error = %v, want context.Canceled", err)
	}
}

func mustRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
