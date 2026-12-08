// Command winres generates a deterministic Windows COFF .syso object file
// containing an RT_VERSION (VS_VERSIONINFO) resource for sunbook.exe using only
// the Go standard library.
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	coffMachineAMD64 = 0x8664
	coffMachineARM64 = 0xAA64

	relocAMD64Addr32NB = 0x0003
	relocARM64Addr32NB = 0x0002

	scnCntInitializedData = 0x00000040
	scnMemRead            = 0x40000000

	rtVersion = 16
	langENUS  = 0x0409
	cpUnicode = 0x04B0
)

type versionInfoOptions struct {
	Version          string
	Arch             string
	ProductName      string
	FileDescription  string
	CompanyName      string
	InternalName     string
	OriginalFilename string
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "winres:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("winres", flag.ContinueOnError)
	ver := fs.String("version", "", "semantic version X.Y.Z or vX.Y.Z")
	arch := fs.String("arch", "amd64", "target GOARCH (amd64 or arm64)")
	out := fs.String("out", "", "output .syso path")
	productName := fs.String("product", "SunBook", "ProductName metadata")
	description := fs.String("description", "SunBook Terminal Code Editor", "FileDescription metadata")
	company := fs.String("company", "SunBook Contributors", "CompanyName metadata")
	originalName := fs.String("original-filename", "sunbook.exe", "OriginalFilename metadata")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if strings.TrimSpace(*ver) == "" {
		return errors.New("--version is required")
	}
	if strings.TrimSpace(*out) == "" {
		return errors.New("--out is required")
	}
	syso, err := buildVersionSYSO(versionInfoOptions{
		Version:          *ver,
		Arch:             *arch,
		ProductName:      *productName,
		FileDescription:  *description,
		CompanyName:      *company,
		InternalName:     strings.TrimSuffix(*originalName, ".exe"),
		OriginalFilename: *originalName,
	})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0755); err != nil {
		return err
	}
	return os.WriteFile(*out, syso, 0644)
}

func parseVersionQuad(raw string) ([4]uint16, string, error) {
	clean := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	base, _, _ := strings.Cut(clean, "-")
	parts := strings.Split(base, ".")
	if len(parts) < 3 || len(parts) > 4 {
		return [4]uint16{}, "", fmt.Errorf("invalid version %q: expected X.Y.Z", raw)
	}
	var quad [4]uint16
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return [4]uint16{}, "", fmt.Errorf("invalid version component %q in %q: %w", p, raw, err)
		}
		quad[i] = uint16(n)
	}
	return quad, clean, nil
}

func buildVersionSYSO(opts versionInfoOptions) ([]byte, error) {
	var machine, relocType uint16
	switch opts.Arch {
	case "amd64":
		machine = coffMachineAMD64
		relocType = relocAMD64Addr32NB
	case "arm64":
		machine = coffMachineARM64
		relocType = relocARM64Addr32NB
	default:
		return nil, fmt.Errorf("unsupported arch %q (expected amd64 or arm64)", opts.Arch)
	}
	quad, cleanVer, err := parseVersionQuad(opts.Version)
	if err != nil {
		return nil, err
	}
	fileVerStr := fmt.Sprintf("%d.%d.%d.%d", quad[0], quad[1], quad[2], quad[3])
	payload := buildVSVersionInfo(quad, [][2]string{
		{"CompanyName", opts.CompanyName},
		{"FileDescription", opts.FileDescription},
		{"FileVersion", fileVerStr},
		{"InternalName", opts.InternalName},
		{"OriginalFilename", opts.OriginalFilename},
		{"ProductName", opts.ProductName},
		{"ProductVersion", cleanVer},
	})
	rsrc, dataRVAOff := buildRsrcSection(payload)
	return buildCOFFObject(machine, relocType, rsrc, dataRVAOff), nil
}

func utf16Null(s string) []byte {
	u := utf16.Encode([]rune(s))
	u = append(u, 0)
	buf := make([]byte, len(u)*2)
	for i, c := range u {
		binary.LittleEndian.PutUint16(buf[i*2:], c)
	}
	return buf
}

func pad4(buf *bytes.Buffer) {
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
}

func buildVersionNode(key string, wType uint16, value []byte, valueLenWords bool, children ...[]byte) []byte {
	var buf bytes.Buffer
	// Reserve 6 bytes for wLength, wValueLength, wType.
	buf.Write(make([]byte, 6))
	buf.Write(utf16Null(key))
	if len(value) > 0 || len(children) > 0 {
		pad4(&buf)
	}
	wValueLen := uint16(len(value))
	if valueLenWords {
		wValueLen = uint16(len(value) / 2)
	}
	buf.Write(value)
	for _, child := range children {
		pad4(&buf)
		buf.Write(child)
	}
	raw := buf.Bytes()
	binary.LittleEndian.PutUint16(raw[0:2], uint16(len(raw)))
	binary.LittleEndian.PutUint16(raw[2:4], wValueLen)
	binary.LittleEndian.PutUint16(raw[4:6], wType)
	return raw
}

func buildVSVersionInfo(quad [4]uint16, pairs [][2]string) []byte {
	// VS_FIXEDFILEINFO (52 bytes)
	var fixed [52]byte
	binary.LittleEndian.PutUint32(fixed[0:4], 0xFEEF04BD)                            // dwSignature
	binary.LittleEndian.PutUint32(fixed[4:8], 0x00010000)                            // dwStrucVersion
	binary.LittleEndian.PutUint32(fixed[8:12], uint32(quad[0])<<16|uint32(quad[1]))  // dwFileVersionMS
	binary.LittleEndian.PutUint32(fixed[12:16], uint32(quad[2])<<16|uint32(quad[3])) // dwFileVersionLS
	binary.LittleEndian.PutUint32(fixed[16:20], uint32(quad[0])<<16|uint32(quad[1])) // dwProductVersionMS
	binary.LittleEndian.PutUint32(fixed[20:24], uint32(quad[2])<<16|uint32(quad[3])) // dwProductVersionLS
	binary.LittleEndian.PutUint32(fixed[24:28], 0x0000003F)                          // dwFileFlagsMask
	binary.LittleEndian.PutUint32(fixed[28:32], 0)                                   // dwFileFlags
	binary.LittleEndian.PutUint32(fixed[32:36], 0x00040004)                          // dwFileOS (VOS_NT_WINDOWS32)
	binary.LittleEndian.PutUint32(fixed[36:40], 0x00000001)                          // dwFileType (VFT_APP)
	binary.LittleEndian.PutUint32(fixed[40:44], 0)                                   // dwFileSubtype
	binary.LittleEndian.PutUint32(fixed[44:48], 0)                                   // dwFileDateMS
	binary.LittleEndian.PutUint32(fixed[48:52], 0)                                   // dwFileDateLS

	var strNodes [][]byte
	for _, kv := range pairs {
		if kv[1] == "" {
			continue
		}
		strNodes = append(strNodes, buildVersionNode(kv[0], 1, utf16Null(kv[1]), true))
	}
	strTable := buildVersionNode(fmt.Sprintf("%04x%04x", langENUS, cpUnicode), 1, nil, false, strNodes...)
	strFileInfo := buildVersionNode("StringFileInfo", 1, nil, false, strTable)

	var trans [4]byte
	binary.LittleEndian.PutUint16(trans[0:2], langENUS)
	binary.LittleEndian.PutUint16(trans[2:4], cpUnicode)
	varNode := buildVersionNode("Translation", 0, trans[:], false)
	varFileInfo := buildVersionNode("VarFileInfo", 1, nil, false, varNode)

	return buildVersionNode("VS_VERSION_INFO", 0, fixed[:], false, strFileInfo, varFileInfo)
}

func writeResDir(buf *bytes.Buffer, id, offset uint32, isSubdir bool) {
	// IMAGE_RESOURCE_DIRECTORY (16 bytes): 0 named entries, 1 ID entry.
	var hdr [16]byte
	binary.LittleEndian.PutUint16(hdr[14:16], 1)
	buf.Write(hdr[:])
	// IMAGE_RESOURCE_DIRECTORY_ENTRY (8 bytes)
	var ent [8]byte
	binary.LittleEndian.PutUint32(ent[0:4], id)
	if isSubdir {
		offset |= 0x80000000
	}
	binary.LittleEndian.PutUint32(ent[4:8], offset)
	buf.Write(ent[:])
}

func buildRsrcSection(payload []byte) (raw []byte, dataRVAOffset uint32) {
	var buf bytes.Buffer
	// 3 directory levels * 24 bytes = 72 bytes, followed by 16-byte DataEntry -> payload at offset 88.
	writeResDir(&buf, rtVersion, 24, true)
	writeResDir(&buf, 1, 48, true)
	writeResDir(&buf, langENUS, 72, false)

	dataRVAOffset = uint32(buf.Len()) // 72
	var dataEntry [16]byte
	binary.LittleEndian.PutUint32(dataEntry[0:4], 88) // Section-relative RVA of payload
	binary.LittleEndian.PutUint32(dataEntry[4:8], uint32(len(payload)))
	buf.Write(dataEntry[:])

	buf.Write(payload)
	pad4(&buf)
	return buf.Bytes(), dataRVAOffset
}

func buildCOFFObject(machine, relocType uint16, rsrc []byte, dataRVAOff uint32) []byte {
	const (
		coffHeaderSize = 20
		secHeaderSize  = 40
		relocSize      = 10
		symbolSize     = 18
	)
	rawDataOff := uint32(coffHeaderSize + secHeaderSize)
	relocOff := rawDataOff + uint32(len(rsrc))
	symTableOff := relocOff + relocSize

	var buf bytes.Buffer

	// COFF File Header (20 bytes)
	var fh [coffHeaderSize]byte
	binary.LittleEndian.PutUint16(fh[0:2], machine)
	binary.LittleEndian.PutUint16(fh[2:4], 1) // NumberOfSections
	binary.LittleEndian.PutUint32(fh[8:12], symTableOff)
	binary.LittleEndian.PutUint32(fh[12:16], 1) // NumberOfSymbols
	buf.Write(fh[:])

	// Section Header ".rsrc" (40 bytes)
	var sh [secHeaderSize]byte
	copy(sh[0:8], ".rsrc")
	binary.LittleEndian.PutUint32(sh[16:20], uint32(len(rsrc)))
	binary.LittleEndian.PutUint32(sh[20:24], rawDataOff)
	binary.LittleEndian.PutUint32(sh[24:28], relocOff)
	binary.LittleEndian.PutUint16(sh[32:34], 1) // NumberOfRelocations
	binary.LittleEndian.PutUint32(sh[36:40], scnCntInitializedData|scnMemRead)
	buf.Write(sh[:])

	// Raw ".rsrc" section data
	buf.Write(rsrc)

	// Relocation Entry (10 bytes): relocate DataEntry.DataRVA against ".rsrc" symbol 0
	var rel [relocSize]byte
	binary.LittleEndian.PutUint32(rel[0:4], dataRVAOff)
	binary.LittleEndian.PutUint32(rel[4:8], 0) // SymbolTableIndex
	binary.LittleEndian.PutUint16(rel[8:10], relocType)
	buf.Write(rel[:])

	// Symbol Table (18 bytes): static ".rsrc" section symbol
	var sym [symbolSize]byte
	copy(sym[0:8], ".rsrc")
	binary.LittleEndian.PutUint16(sym[12:14], 1) // SectionNumber (1-based)
	sym[16] = 3                                  // IMAGE_SYM_CLASS_STATIC
	buf.Write(sym[:])

	// String Table (4 bytes, length = 4 -> empty)
	var strTab [4]byte
	binary.LittleEndian.PutUint32(strTab[0:4], 4)
	buf.Write(strTab[:])

	return buf.Bytes()
}
