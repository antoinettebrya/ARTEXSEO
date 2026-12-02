package seoimage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"golang.org/x/image/webp"
)

func testRaster(t *testing.T) (*image.NRGBA, []byte) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 2, 3))
	for y := range 3 {
		for x := range 2 {
			img.SetNRGBA(x, y, color.NRGBA{R: uint8(75*y + 20*x), G: 25, B: 180, A: uint8(127 + 10*y)})
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	return img, encoded.Bytes()
}

func pngTestChunk(kind string, data []byte) []byte {
	buf := make([]byte, 8+len(data)+4)
	binary.BigEndian.PutUint32(buf[:4], uint32(len(data)))
	copy(buf[4:8], kind)
	copy(buf[8:], data)
	binary.BigEndian.PutUint32(buf[len(buf)-4:], crc32.ChecksumIEEE(buf[4:len(buf)-4]))
	return buf
}

func testTIFFOrientation(value byte) []byte {
	return []byte{'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0, 0x12, 1, 3, 0, 1, 0, 0, 0, value, 0, 0, 0, 0, 0, 0, 0}
}

func appendAfterPNGHeader(raw []byte, chunks ...[]byte) []byte {
	out := append([]byte(nil), raw[:33]...)
	for _, chunk := range chunks {
		out = append(out, chunk...)
	}
	return append(out, raw[33:]...)
}

func TestSanitizeWebPUsesVerifiedOrientedPixels(t *testing.T) {
	before, raw := testRaster(t)
	private := pngTestChunk("tEXt", []byte("Private\x00owner-data"))
	metadata := pngTestChunk("eXIf", testTIFFOrientation(6))
	raw = appendAfterPNGHeader(raw, metadata, private)
	first, err := Sanitize(raw)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Sanitize(raw)
	if err != nil || !bytes.Equal(first.Data, again.Data) || first.SHA256 != again.SHA256 {
		t.Fatalf("sanitization is not deterministic: %v", err)
	}
	if first.Format != "webp" || first.MIME != WebPMIME || first.Width != 3 || first.Height != 2 ||
		first.InputSHA256 != imageHash(raw) || first.SHA256 != imageHash(first.Data) || first.Size != len(first.Data) ||
		string(first.Data[8:16]) != "WEBPVP8L" {
		t.Fatalf("wrong clean asset metadata: %+v", first)
	}
	output, err := webp.Decode(bytes.NewReader(first.Data))
	if err != nil {
		t.Fatal(err)
	}
	for y := range first.Height {
		for x := range first.Width {
			want := before.NRGBAAt(y, 2-x)
			if got := color.NRGBAModel.Convert(output.At(x, y)).(color.NRGBA); got != want {
				t.Fatalf("rotated pixel %d,%d = %v, expected %v", x, y, got, want)
			}
		}
	}
	if bytes.Contains(first.Data, []byte("owner-data")) {
		t.Fatal("the result retained private PNG metadata")
	}
	processed, err := Sanitize(first.Data)
	if err != nil || !bytes.Equal(processed.Data, first.Data) {
		t.Fatalf("the clean VP8L format could not be re-ingested: %v", err)
	}
}

func TestSanitizeJPEGOrientation(t *testing.T) {
	img, _ := testRaster(t)
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, img, nil); err != nil {
		t.Fatal(err)
	}
	raw := encoded.Bytes()
	exif := append([]byte("Exif\x00\x00"), testTIFFOrientation(8)...)
	marker := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(2+len(exif)))
	in := append([]byte(nil), raw[:2]...)
	in = append(in, marker...)
	in = append(in, exif...)
	in = append(in, raw[2:]...)
	out, err := Sanitize(in)
	if err != nil || out.Width != 3 || out.Height != 2 {
		t.Fatalf("JPEG orientation was not applied: %v", err)
	}
}

func TestSanitizeAspectOccursAfterOrientation(t *testing.T) {
	before, raw := testRaster(t)
	raw = appendAfterPNGHeader(raw, pngTestChunk("eXIf", testTIFFOrientation(6)))
	asset, err := SanitizeAspect(raw, "3:2")
	if err != nil || asset.Width != 3 || asset.Height != 2 {
		t.Fatalf("crop was not based on oriented dimensions: %+v %v", asset, err)
	}
	cropped, err := SanitizeAspect(raw, "1:1")
	if err != nil || cropped.Width != 2 || cropped.Height != 2 {
		t.Fatalf("expected an approved 2x2 square crop: %+v %v", cropped, err)
	}
	pixels, err := webp.Decode(bytes.NewReader(cropped.Data))
	if err != nil {
		t.Fatal(err)
	}
	if got := color.NRGBAModel.Convert(pixels.At(0, 0)); got != before.NRGBAAt(0, 2) {
		t.Fatalf("the square crop altered source pixels: %v", got)
	}
}

func TestSanitizeRejectsInvalidOrOversizedRasters(t *testing.T) {
	_, valid := testRaster(t)
	header := append([]byte(nil), valid[16:29]...)
	binary.BigEndian.PutUint32(header[:4], uint32(MaxDimension+1))
	large := append(append([]byte(nil), valid[:8]...), pngTestChunk("IHDR", header)...)
	large = append(large, valid[33:]...)
	for _, tc := range []struct {
		name string
		raw  []byte
		want error
	}{
		{"oversized input", make([]byte, MaxInputBytes+1), ErrImageLimit},
		{"oversized width", large, ErrImageLimit},
		{"not a raster", []byte("<svg/>"), ErrImageFormat},
		{"truncated PNG", valid[:len(valid)-3], ErrImageFormat},
		{"animated PNG", appendAfterPNGHeader(valid, pngTestChunk("acTL", []byte{0, 0, 0, 1, 0, 0, 0, 0})), ErrImageFormat},
		{"malformed EXIF", appendAfterPNGHeader(valid, pngTestChunk("eXIf", testTIFFOrientation(9))), ErrImageFormat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Sanitize(tc.raw); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}
