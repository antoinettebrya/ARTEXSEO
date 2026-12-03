package seoimage

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"

	"github.com/HugoSmits86/nativewebp"
	"golang.org/x/image/webp"
)

const (
	MaxInputBytes  = 16 << 20
	MaxOutputBytes = 1 << 20
	MaxDimension   = 4096
	MaxPixels      = 4 * 1024 * 1024
	WebPMIME       = "image/webp"
)

var (
	ErrImageLimit  = errors.New("image exceeds permitted bytes or dimensions")
	ErrImageFormat = errors.New("invalid or unsupported static image")
)

type Asset struct {
	Data        []byte `json:"-"`
	InputSHA256 string `json:"input_sha256"`
	SHA256      string `json:"sha256"`
	MIME        string `json:"mime"`
	Format      string `json:"format"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Size        int    `json:"size"`
}

func acceptableDimensions(width, height int) bool {
	return width > 0 && height > 0 && width <= MaxDimension && height <= MaxDimension &&
		width*height <= MaxPixels
}

// ValidateStaticWebP verifies a bounded single-frame raster without changing
// the bytes frozen by the screenshot or image capture.
func ValidateStaticWebP(raw []byte) error {
	if len(raw) > MaxOutputBytes {
		return ErrImageLimit
	}
	if _, err := chunkOrientationMetadata(raw, true); err != nil {
		return err
	}
	config, err := webp.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return ErrImageFormat
	}
	if !acceptableDimensions(config.Width, config.Height) {
		return ErrImageLimit
	}
	frame, err := webp.Decode(bytes.NewReader(raw))
	if err != nil || frame.Bounds().Dx() != config.Width || frame.Bounds().Dy() != config.Height {
		return ErrImageFormat
	}
	return nil
}

func imageHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Sanitize fully decodes a bounded static raster, applies its camera
// orientation and emits a deterministic single-frame WebP with no metadata.
func Sanitize(raw []byte) (Asset, error) {
	return SanitizeAspect(raw, "flexible")
}

// SanitizeAspect center-crops the oriented raster to the approved ratio.
// Visual review receives this exact crop, including any clipped content.
func SanitizeAspect(raw []byte, ratio string) (Asset, error) {
	var asset Asset
	if len(raw) > MaxInputBytes {
		return asset, ErrImageLimit
	}
	ratioWidth, ratioHeight, valid := aspectRatio(ratio)
	if !valid {
		return asset, ErrContract
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || format != "jpeg" && format != "png" && format != "webp" {
		return asset, ErrImageFormat
	}
	if !acceptableDimensions(config.Width, config.Height) {
		return asset, ErrImageLimit
	}
	orientation, err := rasterOrientation(raw, format)
	if err != nil {
		return asset, err
	}
	var decoded image.Image
	if format == "webp" {
		decoded, err = nativewebp.DecodeIgnoreAlphaFlag(bytes.NewReader(raw))
	} else {
		decoded, _, err = image.Decode(bytes.NewReader(raw))
	}
	if err != nil || decoded.Bounds().Dx() != config.Width || decoded.Bounds().Dy() != config.Height {
		return asset, ErrImageFormat
	}
	oriented := orientRaster(decoded, orientation)
	if ratioWidth != 0 {
		w, h := oriented.Bounds().Dx(), oriented.Bounds().Dy()
		scale := min(w/ratioWidth, h/ratioHeight)
		if scale == 0 {
			return asset, ErrImageFormat
		}
		width, height := scale*ratioWidth, scale*ratioHeight
		if width != w || height != h {
			cropped := image.NewNRGBA(image.Rect(0, 0, width, height))
			draw.Draw(cropped, cropped.Bounds(), oriented, image.Pt((w-width)/2, (h-height)/2), draw.Src)
			oriented = cropped
		}
	}
	var wire bytes.Buffer
	if err := nativewebp.Encode(&wire, oriented, &nativewebp.Options{
		CompressionLevel: nativewebp.DefaultCompression,
	}); err != nil {
		return asset, ErrImageFormat
	}
	out := wire.Bytes()
	if len(out) > MaxOutputBytes {
		return asset, ErrImageLimit
	}
	// The pinned encoder must emit the simple RIFF/VP8L format. This
	// excludes EXIF, text chunks, ICC profiles and extra embedded data.
	if len(out) < 20 || string(out[:4]) != "RIFF" || string(out[8:16]) != "WEBPVP8L" ||
		int64(binary.LittleEndian.Uint32(out[4:8]))+8 != int64(len(out)) ||
		int64(binary.LittleEndian.Uint32(out[16:20]))+20 != int64(len(out)) {
		return asset, ErrImageFormat
	}
	clean, err := webp.Decode(bytes.NewReader(out))
	if err != nil || clean.Bounds() != oriented.Bounds() {
		return asset, ErrImageFormat
	}
	return Asset{Data: out, InputSHA256: imageHash(raw), SHA256: imageHash(out), MIME: WebPMIME, Format: "webp",
		Width: clean.Bounds().Dx(), Height: clean.Bounds().Dy(), Size: len(out)}, nil
}

func orientRaster(src image.Image, orientation int) *image.NRGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	outWidth, outHeight := w, h
	if orientation >= 5 {
		outWidth, outHeight = h, w
	}
	out := image.NewNRGBA(image.Rect(0, 0, outWidth, outHeight))
	start := src.Bounds().Min
	if orientation == 1 {
		draw.Draw(out, out.Bounds(), src, start, draw.Src)
		return out
	}
	for y := range outHeight {
		for x := range outWidth {
			sx, sy := x, y
			switch orientation {
			case 2:
				sx = w - 1 - x
			case 3:
				sx, sy = w-1-x, h-1-y
			case 4:
				sy = h - 1 - y
			case 5:
				sx, sy = y, x
			case 6:
				sx, sy = y, h-1-x
			case 7:
				sx, sy = w-1-y, h-1-x
			case 8:
				sx, sy = w-1-y, x
			}
			pixel := color.NRGBAModel.Convert(src.At(start.X+sx, start.Y+sy)).(color.NRGBA)
			out.SetNRGBA(x, y, pixel)
		}
	}
	return out
}
