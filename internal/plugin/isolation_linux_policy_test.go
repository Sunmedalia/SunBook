package plugin

import (
	"slices"
	"strings"
	"testing"
)

func TestBuildLinuxSandboxPolicyBoundaries(t *testing.T) {
	entry := Entry{
		Directory: "/opt/sunbook/plugins/demo",
		Manifest: Manifest{
			ID:      "demo",
			Command: []string{"python3", "-B", "main.py"},
		},
	}
	pol := buildLinuxSandboxPolicy(entry, "/usr/bin/python3", entry.Manifest.Command[1:], "/tmp/sunbook-scratch")
	if pol.AllowNetwork {
		t.Fatal("network should be blocked by default")
	}
	if !slices.Contains(pol.RODirs, entry.Directory) {
		t.Fatal("plugin directory missing from RO dirs")
	}
	if !slices.Contains(pol.RODirs, "/etc/pki") {
		t.Fatal("/etc/pki missing from RO dirs for native Go TLS roots")
	}
	if slices.Contains(pol.RWDirs, entry.Directory) {
		t.Fatal("plugin directory must not be writable")
	}
	if !slices.Equal(pol.RWDirs, []string{"/tmp/sunbook-scratch"}) {
		t.Fatalf("unexpected RWDirs: %v", pol.RWDirs)
	}
	if slices.Contains(pol.ROFiles, "/etc/resolv.conf") {
		t.Fatal("DNS config should not be added when network is disabled")
	}
	for _, procFile := range []string{"/proc/stat", "/proc/meminfo", "/proc/loadavg"} {
		if !slices.Contains(pol.ROFiles, procFile) {
			t.Fatalf("expected aggregate system metric file %s in ROFiles: %v", procFile, pol.ROFiles)
		}
	}
	if slices.Contains(pol.RODirs, "/proc") {
		t.Fatal("/proc root directory must never be exposed in RODirs")
	}
	encoded, err := pol.encode()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeLinuxSandboxPolicy(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.ExecPath != "/usr/bin/python3" || !slices.Equal(decoded.Argv, []string{"/usr/bin/python3", "-B", "main.py"}) {
		t.Fatalf("round-trip mismatch: %+v", decoded)
	}

	entry.Manifest.Permissions = []string{Network}
	netPol := buildLinuxSandboxPolicy(entry, "/usr/bin/python3", entry.Manifest.Command[1:], "/tmp/sunbook-scratch")
	if !netPol.AllowNetwork || !slices.Contains(netPol.ROFiles, "/etc/resolv.conf") {
		t.Fatalf("network policy missing DNS access: %+v", netPol)
	}
}

func TestLinuxIsolationDescriptionsHonestAcrossABIs(t *testing.T) {
	noNet := Manifest{}
	withNet := Manifest{Permissions: []string{Network}}
	if got := linuxIsolationDescription(0, noNet); !strings.Contains(got, "unavailable") {
		t.Fatalf("ABI 0 description = %q", got)
	}
	if got := linuxIsolationDescription(3, noNet); !strings.Contains(got, "network unrestricted") {
		t.Fatalf("ABI 3 description = %q", got)
	}
	if got := linuxIsolationDescription(4, noNet); !strings.Contains(got, "network blocked") {
		t.Fatalf("ABI 4 no-net description = %q", got)
	}
	if got := linuxIsolationDescription(4, withNet); !strings.Contains(got, "network allowed") {
		t.Fatalf("ABI 4 net description = %q", got)
	}
	for _, abi := range []int{0, 3, 4, 8, 11} {
		for _, m := range []Manifest{noNet, withNet} {
			// Must fit unclipped inside the narrow 45-column plugin review modal (37 inner cols).
			if got := linuxIsolationDescription(abi, m); len(got) > 37 {
				t.Fatalf("ABI %d description %q (%d chars) exceeds 37-col narrow modal width", abi, got, len(got))
			}
		}
	}
	if got := linuxFileAccessDescription(0); !strings.Contains(got, "unavailable") {
		t.Fatalf("ABI 0 file desc = %q", got)
	}
	if got := linuxFileAccessDescription(1); !strings.Contains(got, "Landlock") {
		t.Fatalf("ABI 1 file desc = %q", got)
	}
}
