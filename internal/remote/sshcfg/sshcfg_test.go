package sshcfg

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseTarget(t *testing.T) {
	tests := []struct {
		raw     string
		want    Target
		wantErr bool
	}{
		{raw: "devbox", want: Target{Host: "devbox"}},
		{raw: "alice@devbox", want: Target{User: "alice", Host: "devbox"}},
		{raw: "alice@devbox:2222", want: Target{User: "alice", Host: "devbox", Port: 2222}},
		{raw: "alice@devbox:/srv/app", want: Target{User: "alice", Host: "devbox", Path: "/srv/app"}},
		{raw: "ssh://alice@10.0.0.5:2200/home/alice/repo", want: Target{User: "alice", Host: "10.0.0.5", Port: 2200, Path: "/home/alice/repo"}},
		{raw: "ssh://devbox/~/work", want: Target{Host: "devbox", Path: "~/work"}},
		{raw: "[::1]:2222", want: Target{Host: "::1", Port: 2222}},
		{raw: "[::1]:/tmp/proj", want: Target{Host: "::1", Path: "/tmp/proj"}},
		// Security: reject SSH flag injection and whitespace/control characters.
		{raw: "-oProxyCommand=id", wantErr: true},
		{raw: "ssh://-oProxyCommand=id/tmp", wantErr: true},
		{raw: "-user@host", wantErr: true},
		{raw: "host name", wantErr: true},
		{raw: "", wantErr: true},
	}
	for _, tc := range tests {
		got, err := ParseTarget(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseTarget(%q) expected error, got %+v", tc.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseTarget(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseTarget(%q) = %+v, want %+v", tc.raw, got, tc.want)
		}
	}
}

func TestLoadHostsWithIncludeAndWildcards(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "conf.d")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	inc := filepath.Join(sub, "prod.conf")
	if err := os.WriteFile(inc, []byte(`
# Included hosts
Host prod-web
  HostName 10.10.1.5
  User deploy
  Port 2222
  ProxyJump bastion
`), 0600); err != nil {
		t.Fatal(err)
	}
	mainCfg := filepath.Join(dir, "config")
	if err := os.WriteFile(mainCfg, []byte(`
Include conf.d/*.conf

Host *
  ServerAliveInterval 30

Host devbox staging
  HostName 192.168.1.10
  User alice
  IdentityFile ~/.ssh/id_ed25519

Host *.internal !secret
  User ignored
`), 0600); err != nil {
		t.Fatal(err)
	}

	hosts, err := LoadHosts(mainCfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 3 {
		t.Fatalf("got %d hosts (%+v), want 3", len(hosts), hosts)
	}
	if hosts[0].Alias != "prod-web" || hosts[0].HostName != "10.10.1.5" || hosts[0].User != "deploy" || hosts[0].Port != 2222 || hosts[0].ProxyJump != "bastion" {
		t.Fatalf("unexpected prod-web entry: %+v", hosts[0])
	}
	if hosts[1].Alias != "devbox" || hosts[2].Alias != "staging" || hosts[1].User != "alice" {
		t.Fatalf("unexpected multi-host entries: %+v, %+v", hosts[1], hosts[2])
	}
}
