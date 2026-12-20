package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"unicode/utf8"

	"github.com/nathabonfim59/fazai/internal/mcp"
)

const (
	// maxBrowserImageRaw bounds the whole protocol screenshot object before parsing.
	maxBrowserImageRaw = 8 << 20
	// maxBrowserImageBytes bounds the decoded image bytes; the extension enforces the same cap.
	maxBrowserImageBytes = 5 << 20
	// maxBrowserImageDim and maxBrowserImagePixels bound a decoded bitmap before allocating RGBA
	// pixels, so a small compressed file cannot make the decoder consume unbounded memory.
	maxBrowserImageDim    = 16384
	maxBrowserImagePixels = 36_000_000
	maxBrowserImageText   = 64 << 10
)

const browserImageNotice = "This image is the active browser tab, not a desktop screenshot: its pixels are not desktop coordinates and cannot be used with desktop pointer tools."

// browserImageResult converts one protocol screenshot result ({text,data,mimeType}) into an MCP
// result with a text block and a PNG image block whose long edge is at most maxImageEdge. The tabs
// image never enters the desktop screenshot map.
func browserImageResult(ctx context.Context, raw json.RawMessage) (mcp.CallResult, error) {
	if err := ctx.Err(); err != nil {
		return mcp.CallResult{}, err
	}
	if len(raw) == 0 {
		return mcp.CallResult{}, errors.New("result is missing")
	}
	if len(raw) > maxBrowserImageRaw {
		return mcp.CallResult{}, fmt.Errorf("result is larger than %d bytes", maxBrowserImageRaw)
	}
	var res struct {
		Text     *string `json:"text"`
		Data     *string `json:"data"`
		MimeType *string `json:"mimeType"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return mcp.CallResult{}, errors.New("result is not a JSON object")
	}
	if res.Text == nil || *res.Text == "" {
		return mcp.CallResult{}, errors.New("result is missing text")
	}
	if len(*res.Text) > maxBrowserImageText || !utf8.ValidString(*res.Text) {
		return mcp.CallResult{}, errors.New("result text is invalid or too large")
	}
	if res.Data == nil || *res.Data == "" {
		return mcp.CallResult{}, errors.New("result is missing image data")
	}
	if res.MimeType == nil {
		return mcp.CallResult{}, errors.New("result is missing image mimeType")
	}

	var wantFormat string
	switch *res.MimeType {
	case "image/png":
		wantFormat = "png"
	case "image/jpeg":
		wantFormat = "jpeg"
	default:
		return mcp.CallResult{}, errors.New("image mimeType must be image/png or image/jpeg")
	}

	encoded := *res.Data
	if len(encoded) > base64.StdEncoding.EncodedLen(maxBrowserImageBytes) {
		return mcp.CallResult{}, fmt.Errorf("image data is larger than %d bytes", maxBrowserImageBytes)
	}
	if !browserBase64Alphabet(encoded) {
		return mcp.CallResult{}, errors.New("image data is not valid base64")
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) == 0 {
		return mcp.CallResult{}, errors.New("image data is not valid base64")
	}
	if len(data) > maxBrowserImageBytes {
		return mcp.CallResult{}, fmt.Errorf("image data is larger than %d bytes", maxBrowserImageBytes)
	}
	if err := ctx.Err(); err != nil {
		return mcp.CallResult{}, err
	}

	// DecodeConfig only reads the header: validate dimensions and pixels before decoding pixels.
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return mcp.CallResult{}, errors.New("image data is not a valid image")
	}
	if format != wantFormat {
		return mcp.CallResult{}, fmt.Errorf("image format %s does not match mimeType %s", format, *res.MimeType)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return mcp.CallResult{}, errors.New("image has invalid dimensions")
	}
	if cfg.Width > maxBrowserImageDim || cfg.Height > maxBrowserImageDim {
		return mcp.CallResult{}, fmt.Errorf("image dimensions %dx%d exceed the %d pixel limit per edge", cfg.Width, cfg.Height, maxBrowserImageDim)
	}
	if int64(cfg.Width) > int64(maxBrowserImagePixels)/int64(cfg.Height) {
		return mcp.CallResult{}, fmt.Errorf("image %dx%d exceeds the %d pixel limit", cfg.Width, cfg.Height, maxBrowserImagePixels)
	}
	if err := ctx.Err(); err != nil {
		return mcp.CallResult{}, err
	}

	src, decodedFormat, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return mcp.CallResult{}, errors.New("image data could not be decoded")
	}
	if decodedFormat != wantFormat {
		return mcp.CallResult{}, fmt.Errorf("image format %s does not match mimeType %s", decodedFormat, *res.MimeType)
	}
	if b := src.Bounds(); b.Dx() != cfg.Width || b.Dy() != cfg.Height {
		return mcp.CallResult{}, errors.New("image dimensions changed while decoding")
	}
	if err := ctx.Err(); err != nil {
		return mcp.CallResult{}, err
	}

	rgba, err := browserRGBA(ctx, src)
	if err != nil {
		return mcp.CallResult{}, err
	}
	scaled, err := scaleDown(ctx, rgba, maxImageEdge)
	if err != nil {
		return mcp.CallResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return mcp.CallResult{}, err
	}

	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, scaled); err != nil {
		return mcp.CallResult{}, fmt.Errorf("encode image: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return mcp.CallResult{}, err
	}
	return mcp.CallResult{Content: []mcp.Content{
		{Type: "text", Text: *res.Text + "\n" + browserImageNotice},
		{Type: "image", Data: base64.StdEncoding.EncodeToString(buf.Bytes()), MimeType: "image/png"},
	}}, nil
}

// browserBase64Alphabet rejects whitespace and other characters a permissive decoder would skip,
// leaving padding placement to the decoder.
func browserBase64Alphabet(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '+', c == '/', c == '=':
		default:
			return false
		}
	}
	return true
}

// browserRGBA converts decoded pixels to one RGBA image for scaleDown, checking ctx around the
// conversion. An already top-left-anchored RGBA image is reused.
func browserRGBA(ctx context.Context, src image.Image) (*image.RGBA, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b := src.Bounds()
	if rgba, ok := src.(*image.RGBA); ok && b.Min == (image.Point{}) {
		return rgba, nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return dst, nil
}
