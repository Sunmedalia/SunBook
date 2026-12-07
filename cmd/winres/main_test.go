package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestBuildVersionSYSOAndDeterministicOutput(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			out1 := filepath.Join(t.TempDir(), "r1.syso")
			out2 := filepath.Join(t.TempDir(), "r2.syso")
			for _, out := range []string{out1, out2} {
				if err := run([]string{"--version", "v0.5.5", "--arch", arch, "--out", out}); err != nil {
					t.Fatalf("winres failed: %v", err)
				}
			}
			b1, err := os.ReadFile(out1)
			if err != nil {
				t.Fatal(err)
			}
			b2, err := os.ReadFile(out2)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(b1, b2) {
				t.Fatal("winres output is not deterministic")
			}
			wantMachine := uint16(coffMachineAMD64)
			if arch == "arm64" {
				wantMachine = coffMachineARM64
			}
			if got := binary.LittleEndian.Uint16(b1[0:2]); got != wantMachine {
				t.Fatalf("COFF machine = 0x%x, want 0x%x", got, wantMachine)
			}
			if !bytes.Contains(b1, utf16Null("VS_VERSION_INFO")) {
				t.Fatal("missing VS_VERSION_INFO signature")
			}
			if !bytes.Contains(b1, utf16Null("SunBook")) {
				t.Fatal("missing ProductName SunBook")
			}
			if !bytes.Contains(b1, utf16Null("sunbook.exe")) {
				t.Fatal("missing OriginalFilename sunbook.exe")
			}
			if !bytes.Contains(b1, utf16Null("0.5.5.0")) {
				t.Fatal("missing FileVersion 0.5.5.0")
			}
		})
	}
}
