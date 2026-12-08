package attachment

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/image/webp"
)

func acceptedMIME(mime string) bool {
	return mime == "image/png" || mime == "image/jpeg" || mime == "image/webp"
}

func validate(data []byte, mime string, size int) (int32, int32, error) {
	if len(data) != size || size <= 0 || size > MaxBytes {
		return 0, 0, ErrInvalid
	}

	config, decode, err := decoder(data, mime)
	if err != nil {
		return 0, 0, err
	}

	if config.Width <= 0 || config.Height <= 0 || config.Width > 8192 || config.Height > 8192 ||
		int64(config.Width)*int64(config.Height) > 16_000_000 {
		return 0, 0, invalid("image dimensions exceed limits")
	}

	img, err := decode(bytes.NewReader(data))
	if err != nil {
		return 0, 0, invalid("image cannot be fully decoded")
	}

	if img.Bounds().Dx() != config.Width || img.Bounds().Dy() != config.Height {
		return 0, 0, ErrInvalid
	}

	return int32(config.Width), int32(config.Height), nil
}

func decoder(data []byte, mime string) (image.Config, func(io.Reader) (image.Image, error), error) {
	var (
		config image.Config
		decode func(io.Reader) (image.Image, error)
		err    error
	)

	switch mime {
	case "image/png":
		if !pngEnvelope(data) {
			return config, nil, ErrInvalid
		}

		config, err = png.DecodeConfig(bytes.NewReader(data))
		decode = png.Decode
	case "image/jpeg":
		if !jpegEnvelope(data) {
			return config, nil, ErrInvalid
		}

		config, err = jpeg.DecodeConfig(bytes.NewReader(data))
		decode = jpeg.Decode
	case "image/webp":
		if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" ||
			uint64(binary.LittleEndian.Uint32(data[4:8]))+8 != uint64(len(data)) {
			return config, nil, ErrInvalid
		}

		config, err = webp.DecodeConfig(bytes.NewReader(data))
		decode = webp.Decode
	default:
		return config, nil, ErrInvalid
	}

	return config, decode, err
}

func pngEnvelope(data []byte) bool {
	if len(data) < 8 || !bytes.Equal(data[:8], []byte{137, 80, 78, 71, 13, 10, 26, 10}) {
		return false
	}

	for offset := 8; offset+12 <= len(data); {
		length := int64(binary.BigEndian.Uint32(data[offset : offset+4]))
		end := int64(offset) + 12 + length
		if end > int64(len(data)) {
			return false
		}

		if string(data[offset+4:offset+8]) == "IEND" {
			return length == 0 && end == int64(len(data))
		}

		offset = int(end)
	}

	return false
}

// JPEG decoders ignore bytes after EOI; walk segment boundaries and escaped entropy
// bytes so a second file appended after the first EOI cannot pass validation.
func jpegEnvelope(data []byte) bool {
	if len(data) < 4 || data[0] != 255 || data[1] != 216 {
		return false
	}

	for i := 2; i < len(data); {
		if data[i] != 255 {
			i++
			continue
		}

		i = skipMarkerPadding(data, i)

		if i >= len(data) {
			return false
		}

		marker := data[i]
		i++
		if marker == 217 {
			return i == len(data)
		}

		if marker == 0 || marker >= 208 && marker <= 215 {
			continue
		}

		if i+2 > len(data) {
			return false
		}

		length := int(binary.BigEndian.Uint16(data[i : i+2]))
		if length < 2 || length > len(data)-i {
			return false
		}

		i += length
	}

	return false
}

func ownedObjectKey(key string) bool {
	parts := strings.Split(key, "/")
	if len(parts) != 3 && len(parts) != 5 {
		return false
	}

	if parts[0] != "u" {
		return false
	}

	if _, err := uuid.Parse(parts[1]); err != nil {
		return false
	}

	if _, err := uuid.Parse(parts[2]); err != nil {
		return false
	}

	if len(parts) == 5 {
		if parts[3] != "ready" {
			return false
		}

		if _, err := uuid.Parse(parts[4]); err != nil {
			return false
		}
	}

	return true
}

func skipMarkerPadding(data []byte, i int) int {
	for i < len(data) && data[i] == 255 {
		i++
	}

	return i
}
