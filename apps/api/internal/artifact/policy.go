package artifact

import (
	"bytes"
	"encoding/json"
	"path"
	"strings"
	"unicode/utf8"
)

// Rejection and failure reasons. They are stored as error classes and returned per file.
const (
	ReasonInvalidPath      = "invalid_path"
	ReasonNotRegular       = "not_regular"
	ReasonTooLarge         = "too_large"
	ReasonRunTooLarge      = "run_too_large"
	ReasonTooManyFiles     = "too_many_files"
	ReasonEmpty            = "empty"
	ReasonArchive          = "archive_rejected"
	ReasonUnsupportedType  = "unsupported_type"
	ReasonTypeMismatch     = "type_mismatch"
	ReasonChecksumMismatch = "checksum_mismatch"
	ReasonDuplicate        = "duplicate"
	ReasonReadFailed       = "read_failed"
	ReasonUploadFailed     = "upload_failed"
	ReasonCommitFailed     = "commit_failed"
	ReasonRunEnded         = "run_ended"
)

// allowedExtensions is the allow-list: the extension chooses the type, and the content must then
// prove it. Anything else (HTML, SVG, scripts, office files, archives) is not publishable.
func typeForName(name string) (string, bool) {
	switch strings.ToLower(path.Ext(name)) {
	case ".txt", ".log":
		return "text/plain", true
	case ".md":
		return "text/markdown", true
	case ".csv":
		return "text/csv", true
	case ".json":
		return "application/json", true
	case ".png":
		return "image/png", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".webp":
		return "image/webp", true
	case ".pdf":
		return "application/pdf", true
	default:
		return "", false
	}
}

// archiveMagic lists signatures of archive and compression containers. They are rejected by
// content whatever the file is called; Lambda never extracts anything, so a bomb cannot expand.
func archiveMagic() [][]byte {
	return [][]byte{
		{'P', 'K', 3, 4}, {'P', 'K', 5, 6}, {'P', 'K', 7, 8}, // zip (and docx/xlsx/jar/apk)
		{0x1f, 0x8b},               // gzip
		{0x1f, 0x9d}, {0x1f, 0xa0}, // compress, lzh
		{'B', 'Z', 'h'},                      // bzip2
		{0x37, 0x7a, 0xbc, 0xaf, 0x27, 0x1c}, // 7z
		{0xfd, '7', 'z', 'X', 'Z', 0},        // xz
		{0x28, 0xb5, 0x2f, 0xfd},             // zstd
		{'R', 'a', 'r', '!', 0x1a, 7},        // rar
		{0x04, 0x22, 0x4d, 0x18},             // lz4
		{'M', 'S', 'C', 'F'},                 // cab
		{'!', '<', 'a', 'r', 'c', 'h', '>'},  // ar/deb
		{0xed, 0xab, 0xee, 0xdb},             // rpm
		{'0', '7', '0', '7', '0', '1'},       // cpio (newc)
	}
}

func isArchive(head []byte) bool {
	for _, magic := range archiveMagic() {
		if bytes.HasPrefix(head, magic) {
			return true
		}
	}

	// POSIX tar: "ustar" at offset 257.
	return len(head) >= 262 && bytes.Equal(head[257:262], []byte("ustar"))
}

// contentMatches reports whether data is really what the allow-listed type says. Text types must
// be UTF-8 without NUL or control characters; JSON must parse; binary types need their magic.
func contentMatches(mime string, data []byte) bool {
	switch mime {
	case "image/png":
		return bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	case "image/jpeg":
		return bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff})
	case "image/webp":
		return len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP"
	case "application/pdf":
		return bytes.HasPrefix(data, []byte("%PDF-"))
	case "application/json":
		return plainText(data) && json.Valid(data)
	case "text/plain", "text/markdown", "text/csv":
		return plainText(data)
	default:
		return false
	}
}

func plainText(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}

	for _, b := range data {
		if b < 0x20 && b != '\t' && b != '\n' && b != '\r' || b == 0x7f {
			return false
		}
	}

	return true
}

// classify returns the content type for a file or the reason it is refused. head is the start
// of the file; data is the whole file (needed for text and JSON checks).
func classify(name string, data []byte) (string, string) {
	if len(data) == 0 {
		return "", ReasonEmpty
	}

	head := data[:min(len(data), 512)]
	if isArchive(head) {
		return "", ReasonArchive
	}

	mime, ok := typeForName(name)
	if !ok {
		return "", ReasonUnsupportedType
	}

	if !contentMatches(mime, data) {
		return "", ReasonTypeMismatch
	}

	return mime, ""
}
