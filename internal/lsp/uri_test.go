package lsp

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
)

func TestURIAndPathWindowsAndPOSIX(t *testing.T) {
	t.Run("windows drive roundtrip", func(t *testing.T) {
		gotURI := URIForOS(`C:\Users\Alice\My Project\main.go`, "windows")
		wantURI := "file:///C:/Users/Alice/My%20Project/main.go"
		if gotURI != wantURI {
			t.Fatalf("URIForOS = %q, want %q", gotURI, wantURI)
		}
		gotPath := PathForOS(gotURI, "windows")
		wantPath := `C:\Users\Alice\My Project\main.go`
		if gotPath != wantPath {
			t.Fatalf("PathForOS = %q, want %q", gotPath, wantPath)
		}
	})

	t.Run("windows percent-encoded colon from language server", func(t *testing.T) {
		gotPath := PathForOS("file:///c%3A/repo/src/%E4%B8%AD%E6%96%87.go", "windows")
		wantPath := `c:\repo\src\中文.go`
		if gotPath != wantPath {
			t.Fatalf("PathForOS = %q, want %q", gotPath, wantPath)
		}
	})

	t.Run("windows UNC roundtrip", func(t *testing.T) {
		gotURI := URIForOS(`\\filesrv\share\pkg\app.go`, "windows")
		wantURI := "file://filesrv/share/pkg/app.go"
		if gotURI != wantURI {
			t.Fatalf("URIForOS UNC = %q, want %q", gotURI, wantURI)
		}
		gotPath := PathForOS(gotURI, "windows")
		wantPath := `\\filesrv\share\pkg\app.go`
		if gotPath != wantPath {
			t.Fatalf("PathForOS UNC = %q, want %q", gotPath, wantPath)
		}
	})

	t.Run("posix roundtrip", func(t *testing.T) {
		gotURI := URIForOS("/home/alice/my repo/main.go", "linux")
		wantURI := "file:///home/alice/my%20repo/main.go"
		if gotURI != wantURI {
			t.Fatalf("URIForOS posix = %q, want %q", gotURI, wantURI)
		}
		gotPath := PathForOS(gotURI, "linux")
		wantPath := "/home/alice/my repo/main.go"
		if gotPath != wantPath {
			t.Fatalf("PathForOS posix = %q, want %q", gotPath, wantPath)
		}
	})

	t.Run("posix literal backslash preserved across host OS", func(t *testing.T) {
		raw := `/srv/project/docs\draft.txt`
		gotURI := URIForOS(raw, "linux")
		wantURI := "file:///srv/project/docs%5Cdraft.txt"
		if gotURI != wantURI {
			t.Fatalf("URIForOS posix backslash = %q, want %q", gotURI, wantURI)
		}
		gotPath := PathForOS(gotURI, "linux")
		if gotPath != raw {
			t.Fatalf("PathForOS posix backslash = %q, want %q", gotPath, raw)
		}
	})
}

func TestStartStreamWithOSUsesTargetOSURIs(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	clientConn, serverConn := net.Pipe()
	defer serverConn.Close()

	var gotRootURI, gotFolderName, gotOpenURI string
	opened := make(chan struct{}, 1)

	handler := jsonrpc2.HandlerWithError(func(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) (any, error) {
		switch req.Method {
		case "initialize":
			var p struct {
				RootURI          string `json:"rootUri"`
				WorkspaceFolders []struct {
					URI  string `json:"uri"`
					Name string `json:"name"`
				} `json:"workspaceFolders"`
			}
			_ = json.Unmarshal(*req.Params, &p)
			gotRootURI = p.RootURI
			if len(p.WorkspaceFolders) > 0 {
				gotFolderName = p.WorkspaceFolders[0].Name
			}
			return map[string]any{"capabilities": map[string]any{}}, nil
		case "textDocument/didOpen":
			var p struct {
				TextDocument struct {
					URI string `json:"uri"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(*req.Params, &p)
			gotOpenURI = p.TextDocument.URI
			select {
			case opened <- struct{}{}:
			default:
			}
			return nil, nil
		case "shutdown":
			return nil, nil
		}
		return nil, nil
	})
	srv := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(serverConn, jsonrpc2.VSCodeObjectCodec{}), handler)
	defer srv.Close()

	c, err := StartStreamWithOS(ctx, "/srv/project", "linux", config.Server{Command: "mock-linux-lsp"}, clientConn, nil, nil, nil, func(Diagnostics) {}, func(string) {})
	if err != nil {
		t.Fatalf("StartStreamWithOS failed: %v", err)
	}
	defer c.Close()

	if gotRootURI != "file:///srv/project" || gotFolderName != "project" {
		t.Fatalf("initialize got rootUri=%q folderName=%q, want file:///srv/project & project", gotRootURI, gotFolderName)
	}
	c.Open(`/srv/project/docs\draft.txt`, "plaintext", "hello\n", 1)
	select {
	case <-opened:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for textDocument/didOpen")
	}
	if gotOpenURI != "file:///srv/project/docs%5Cdraft.txt" {
		t.Fatalf("didOpen uri = %q, want file:///srv/project/docs%%5Cdraft.txt", gotOpenURI)
	}
	if got := c.Path("file:///srv/project/target.go"); got != "/srv/project/target.go" {
		t.Fatalf("c.Path = %q, want /srv/project/target.go", got)
	}
}
