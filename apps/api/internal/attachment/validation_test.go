package attachment

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"testing"
)

func imageBytes(t *testing.T, mime string) []byte {
	t.Helper()

	var b bytes.Buffer

	img := image.NewRGBA(image.Rect(0, 0, 2, 3))

	var err error
	if mime == "image/png" {
		err = png.Encode(&b, img)
	} else {
		err = jpeg.Encode(&b, img, nil)
	}

	if err != nil {
		t.Fatal(err)
	}

	return b.Bytes()
}

func TestImageValidation(t *testing.T) {
	for _, mime := range []string{"image/png", "image/jpeg"} {
		data := imageBytes(t, mime)
		w, h, err := validate(data, mime, len(data))
		if err != nil || w != 2 || h != 3 {
			t.Fatalf("%s: %d x %d %v", mime, w, h, err)
		}

		for _, bad := range [][]byte{data[:len(data)/2], append(bytes.Clone(data), []byte("<script>alert(1)</script>")...), append(bytes.Clone(data), data...)} {
			if _, _, err := validate(bad, mime, len(bad)); err == nil {
				t.Fatalf("accepted corrupt or polyglot %s", mime)
			}
		}

		if _, _, err := validate(data, "image/webp", len(data)); err == nil {
			t.Fatal("accepted MIME mismatch")
		}

		if _, _, err := validate(data, mime, len(data)+1); err == nil {
			t.Fatal("accepted size mismatch")
		}
	}
}

func FuzzValidate(f *testing.F) {
	var valid bytes.Buffer
	if err := png.Encode(&valid, image.NewRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		f.Fatal(err)
	}

	f.Add(valid.Bytes(), "image/png")
	f.Add([]byte("RIFF\x04\x00\x00\x00WEBP"), "image/webp")
	f.Add([]byte("\xff\xd8\xff\xd9"), "image/jpeg")
	f.Add([]byte("\x89PNG\r\n\x1a\n"), "image/png")
	f.Fuzz(func(t *testing.T, data []byte, mime string) {
		w, h, err := validate(data, mime, len(data))
		if err == nil && (w <= 0 || h <= 0 || int64(w)*int64(h) > 16_000_000 || !acceptedMIME(mime)) {
			t.Fatal("accepted invalid image metadata")
		}
	})
}

func TestWebPValidation(t *testing.T) {
	data, err := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA")
	if err != nil {
		t.Fatal(err)
	}

	w, h, err := validate(data, "image/webp", len(data))
	if err != nil || w != 1 || h != 1 {
		t.Fatalf("WebP: %d x %d: %v", w, h, err)
	}

	data = append(data, []byte("<html>payload</html>")...)
	if _, _, err := validate(data, "image/webp", len(data)); err == nil {
		t.Fatal("WebP trailing payload accepted")
	}
}

func TestImageDimensionsBoundBeforeFullDecode(t *testing.T) {
	data := imageBytes(t, "image/png")
	binary.BigEndian.PutUint32(data[16:20], 10000)
	binary.BigEndian.PutUint32(data[29:33], crc32.ChecksumIEEE(data[12:29]))

	if _, _, err := validate(data, "image/png", len(data)); err == nil {
		t.Fatal("oversized image dimensions accepted")
	}
}
