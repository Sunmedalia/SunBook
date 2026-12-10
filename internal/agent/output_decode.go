package agent

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/korean"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/encoding/unicode"
)

const outputDecodeProbeBytes = 64 * 1024

// TrimTruncatedUTF8Tail trims a trailing incomplete 1–3 byte UTF-8 sequence
// left behind by a bounded byte cap so DecodeCommandOutput stays on the zero-
// copy UTF-8 fast path instead of misclassifying truncated UTF-8 as a legacy
// codepage.
func TrimTruncatedUTF8Tail(b []byte) []byte {
	if len(b) == 0 || utf8.Valid(b) {
		return b
	}
	// At most 3 trailing bytes can form an incomplete UTF-8 rune.
	maxTrim := min(len(b), utf8.UTFMax-1)
	for trim := 1; trim <= maxTrim; trim++ {
		prefix := b[:len(b)-trim]
		if !utf8.Valid(prefix) {
			continue
		}
		// Ensure the trimmed tail really starts with a multi-byte lead byte
		// whose full sequence would extend past len(b).
		tail := b[len(b)-trim:]
		if !utf8.FullRune(tail) && (tail[0]&0xC0) == 0xC0 {
			return prefix
		}
	}
	return b
}

// DecodeCommandOutput decodes raw subprocess stdout/stderr bytes to clean UTF-8.
// Valid UTF-8 takes a zero-transcoding fast path; non-UTF-8 text falls back to
// UTF-16 BOM or the active Windows console/OEM/CJK code page before resorting
// to lossy U+FFFD replacement.
func DecodeCommandOutput(raw []byte) string {
	consoleCP, oemCP, acp := systemCodePages()
	return DecodeCommandOutputWithCP(raw, consoleCP, oemCP, acp)
}

// DecodeCommandOutputWithCP is the platform-independent core of
// DecodeCommandOutput, accepting explicit Windows codepage IDs for testing.
func DecodeCommandOutputWithCP(raw []byte, consoleCP, oemCP, acp uint32) string {
	if len(raw) == 0 {
		return ""
	}
	if utf8.Valid(raw) {
		return string(raw)
	}

	// UTF-16LE / UTF-16BE BOM detection (both BOMs are invalid UTF-8, so zero
	// cost on normal UTF-8 output).
	if len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE {
		if decoded, ok := decodeWithEncoding(raw, unicode.UTF16(unicode.LittleEndian, unicode.UseBOM)); ok {
			return decoded
		}
	} else if len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF {
		if decoded, ok := decodeWithEncoding(raw, unicode.UTF16(unicode.BigEndian, unicode.UseBOM)); ok {
			return decoded
		}
	}

	// Binary guard: if the leading probe or the region around the first invalid
	// UTF-8 byte contains NUL, avoid legacy text transcoding.
	if hasNULInProbe(raw) {
		return strings.ToValidUTF8(string(raw), "\uFFFD")
	}

	if enc := selectWindowsFallbackEncoding(consoleCP, oemCP, acp); enc != nil {
		if decoded, ok := decodeWithEncoding(raw, enc); ok {
			return decoded
		}
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD")
}

func hasNULInProbe(raw []byte) bool {
	head := raw[:min(len(raw), outputDecodeProbeBytes)]
	if bytes.IndexByte(head, 0) >= 0 {
		return true
	}
	// Locate first invalid UTF-8 offset to probe around it too.
	idx := firstInvalidUTF8Offset(raw)
	if idx >= 0 && idx < len(raw) {
		end := min(len(raw), idx+outputDecodeProbeBytes)
		if bytes.IndexByte(raw[idx:end], 0) >= 0 {
			return true
		}
	}
	return false
}

func firstInvalidUTF8Offset(b []byte) int {
	for i := 0; i < len(b); {
		if b[i] < utf8.RuneSelf {
			i++
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size == 1 {
			return i
		}
		i += size
	}
	return -1
}

// selectWindowsFallbackEncoding mirrors fastsh's codepage precedence:
//  1. Active non-UTF-8 console output code page (e.g. chcp 936 / 932 / 949 / 950 / 1252).
//  2. Mapped OEM code page (e.g. detached MCP/headless processes where consoleCP == 0).
//  3. CJK MBCS ANSI code page (932/936/949/950/54936), avoiding blind single-byte
//     Windows-1252 decoding on Western CP437/65001 systems.
func selectWindowsFallbackEncoding(consoleCP, oemCP, acp uint32) encoding.Encoding {
	if consoleCP != 0 && consoleCP != 65001 {
		if enc := windowsCodePageToEncoding(consoleCP); enc != nil {
			return enc
		}
	}
	if oemCP != 0 && oemCP != 65001 {
		if enc := windowsCodePageToEncoding(oemCP); enc != nil {
			return enc
		}
	}
	switch acp {
	case 932, 936, 949, 950, 54936:
		return windowsCodePageToEncoding(acp)
	}
	return nil
}

func windowsCodePageToEncoding(cp uint32) encoding.Encoding {
	switch cp {
	case 866:
		return charmap.CodePage866
	case 874:
		return charmap.Windows874
	case 932:
		return japanese.ShiftJIS
	case 936:
		return simplifiedchinese.GBK
	case 949:
		return korean.EUCKR
	case 950:
		return traditionalchinese.Big5
	case 1250:
		return charmap.Windows1250
	case 1251:
		return charmap.Windows1251
	case 1252:
		return charmap.Windows1252
	case 1253:
		return charmap.Windows1253
	case 1254:
		return charmap.Windows1254
	case 1255:
		return charmap.Windows1255
	case 1256:
		return charmap.Windows1256
	case 1257:
		return charmap.Windows1257
	case 1258:
		return charmap.Windows1258
	case 54936:
		return simplifiedchinese.GB18030
	default:
		return nil
	}
}

func decodeWithEncoding(raw []byte, enc encoding.Encoding) (string, bool) {
	out, err := enc.NewDecoder().Bytes(raw)
	if err != nil {
		return "", false
	}
	// Reject outputs that decoded to NUL-containing binary gibberish.
	if bytes.IndexByte(out, 0) >= 0 {
		return "", false
	}
	if !utf8.Valid(out) {
		return strings.ToValidUTF8(string(out), "\uFFFD"), true
	}
	return string(out), true
}
