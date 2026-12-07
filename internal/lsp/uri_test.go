package lsp

import "testing"

func TestURIAndPathWindowsAndPOSIX(t *testing.T) {
	t.Run("windows drive roundtrip", func(t *testing.T) {
		gotURI := uriForOS(`C:\Users\Alice\My Project\main.go`, "windows")
		wantURI := "file:///C:/Users/Alice/My%20Project/main.go"
		if gotURI != wantURI {
			t.Fatalf("uriForOS = %q, want %q", gotURI, wantURI)
		}
		gotPath := pathForOS(gotURI, "windows")
		wantPath := `C:\Users\Alice\My Project\main.go`
		if gotPath != wantPath {
			t.Fatalf("pathForOS = %q, want %q", gotPath, wantPath)
		}
	})

	t.Run("windows percent-encoded colon from language server", func(t *testing.T) {
		gotPath := pathForOS("file:///c%3A/repo/src/%E4%B8%AD%E6%96%87.go", "windows")
		wantPath := `c:\repo\src\中文.go`
		if gotPath != wantPath {
			t.Fatalf("pathForOS = %q, want %q", gotPath, wantPath)
		}
	})

	t.Run("windows UNC roundtrip", func(t *testing.T) {
		gotURI := uriForOS(`\\filesrv\share\pkg\app.go`, "windows")
		wantURI := "file://filesrv/share/pkg/app.go"
		if gotURI != wantURI {
			t.Fatalf("uriForOS UNC = %q, want %q", gotURI, wantURI)
		}
		gotPath := pathForOS(gotURI, "windows")
		wantPath := `\\filesrv\share\pkg\app.go`
		if gotPath != wantPath {
			t.Fatalf("pathForOS UNC = %q, want %q", gotPath, wantPath)
		}
	})

	t.Run("posix roundtrip", func(t *testing.T) {
		gotURI := uriForOS("/home/alice/my repo/main.go", "linux")
		wantURI := "file:///home/alice/my%20repo/main.go"
		if gotURI != wantURI {
			t.Fatalf("uriForOS posix = %q, want %q", gotURI, wantURI)
		}
		gotPath := pathForOS(gotURI, "linux")
		wantPath := "/home/alice/my repo/main.go"
		if gotPath != wantPath {
			t.Fatalf("pathForOS posix = %q, want %q", gotPath, wantPath)
		}
	})
}
