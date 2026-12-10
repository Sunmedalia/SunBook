package agent

import (
	"bytes"
	"testing"

	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/encoding/traditionalchinese"
	"golang.org/x/text/encoding/unicode"
)

func TestDecodeCommandOutputUTF8FastPath(t *testing.T) {
	in := []byte("hello 世界 🚀\n")
	if got := DecodeCommandOutputWithCP(in, 936, 936, 936); got != string(in) {
		t.Fatalf("UTF-8 fast path altered output: got %q, want %q", got, string(in))
	}
}

func TestDecodeCommandOutputWindowsCodePages(t *testing.T) {
	gbkText := "'foo' 不是内部或外部命令，也不是可运行的程序"
	gbkBytes, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(gbkText))
	if err != nil {
		t.Fatal(err)
	}
	if got := DecodeCommandOutputWithCP(gbkBytes, 936, 936, 936); got != gbkText {
		t.Fatalf("GBK console decode = %q, want %q", got, gbkText)
	}
	// Detached process (consoleCP == 0) should fall back to OEM/CJK ACP.
	if got := DecodeCommandOutputWithCP(gbkBytes, 0, 936, 936); got != gbkText {
		t.Fatalf("GBK detached OEM decode = %q, want %q", got, gbkText)
	}
	if got := DecodeCommandOutputWithCP(gbkBytes, 65001, 437, 936); got != gbkText {
		t.Fatalf("GBK CJK ACP decode = %q, want %q", got, gbkText)
	}

	sjisText := "指定されたファイルが見つかりません"
	sjisBytes, err := japanese.ShiftJIS.NewEncoder().Bytes([]byte(sjisText))
	if err != nil {
		t.Fatal(err)
	}
	if got := DecodeCommandOutputWithCP(sjisBytes, 932, 932, 932); got != sjisText {
		t.Fatalf("ShiftJIS decode = %q, want %q", got, sjisText)
	}

	big5Text := "系統找不到指定的路徑"
	big5Bytes, err := traditionalchinese.Big5.NewEncoder().Bytes([]byte(big5Text))
	if err != nil {
		t.Fatal(err)
	}
	if got := DecodeCommandOutputWithCP(big5Bytes, 950, 950, 950); got != big5Text {
		t.Fatalf("Big5 decode = %q, want %q", got, big5Text)
	}

	cp1252Text := "café résumé"
	cp1252Bytes, err := charmap.Windows1252.NewEncoder().Bytes([]byte(cp1252Text))
	if err != nil {
		t.Fatal(err)
	}
	if got := DecodeCommandOutputWithCP(cp1252Bytes, 1252, 437, 1252); got != cp1252Text {
		t.Fatalf("CP1252 decode = %q, want %q", got, cp1252Text)
	}
	// On Western CP437/65001 host (console=65001, oem=437, acp=1252), invalid UTF-8
	// must not blindly transcode as CP1252 (matching fastsh's CJK-only ACP rule).
	if got := DecodeCommandOutputWithCP(cp1252Bytes, 65001, 437, 1252); got == cp1252Text {
		t.Fatalf("unexpected CP1252 ACP fallback on UTF-8 Western host")
	}
}

func TestDecodeCommandOutputUTF16AndBinaryGuard(t *testing.T) {
	orig := "Windows UTF-16LE 输出"
	utf16Bytes, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().Bytes([]byte(orig))
	if err != nil {
		t.Fatal(err)
	}
	if got := DecodeCommandOutputWithCP(utf16Bytes, 65001, 65001, 65001); got != orig {
		t.Fatalf("UTF-16LE BOM decode = %q, want %q", got, orig)
	}

	// Binary payload with NUL byte + invalid UTF-8 must NOT be decoded as GBK.
	bin := []byte{0x89, 'P', 'N', 'G', 0x00, 0xFF, 0xFE, 0x00}
	got := DecodeCommandOutputWithCP(bin, 936, 936, 936)
	if !bytes.Contains([]byte(got), []byte("\uFFFD")) {
		t.Fatalf("binary payload should use lossy UTF-8 replacement, got %q", got)
	}
}

func TestTrimTruncatedUTF8Tail(t *testing.T) {
	full := []byte("abc世界")
	// Chop the last 2 bytes of '界' (3-byte UTF-8 rune).
	cut := full[:len(full)-2]
	trimmed := TrimTruncatedUTF8Tail(cut)
	if string(trimmed) != "abc世" {
		t.Fatalf("TrimTruncatedUTF8Tail = %q, want %q", string(trimmed), "abc世")
	}
	// Genuine GBK bytes must not be silently truncated as partial UTF-8.
	gbkBytes, _ := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("测试"))
	if got := TrimTruncatedUTF8Tail(gbkBytes); !bytes.Equal(got, gbkBytes) {
		t.Fatalf("TrimTruncatedUTF8Tail altered non-UTF-8 GBK bytes: %x vs %x", got, gbkBytes)
	}
}
