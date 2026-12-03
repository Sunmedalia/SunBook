package askpass

import (
	"context"
	"testing"
)

func TestClassifyPrompt(t *testing.T) {
	p1 := ClassifyPrompt("alice@devbox's password:")
	if p1.Kind != KindPassword || !p1.Secret {
		t.Fatalf("unexpected password classification: %+v", p1)
	}
	p2 := ClassifyPrompt("Enter passphrase for key '/Users/a/.ssh/id_ed25519':")
	if p2.Kind != KindPassphrase || !p2.Secret {
		t.Fatalf("unexpected passphrase classification: %+v", p2)
	}
	p3 := ClassifyPrompt("The authenticity of host 'devbox' can't be established.\nAre you sure you want to continue connecting (yes/no/[fingerprint])?")
	if p3.Kind != KindHostKeyConfirm || p3.Secret {
		t.Fatalf("unexpected hostkey classification: %+v", p3)
	}
}

func TestBrokerTokenAuthAndResponse(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var gotPrompt Prompt
	broker, err := StartBroker(ctx, "/bin/true", func(_ context.Context, p Prompt) (string, bool) {
		gotPrompt = p
		if p.Kind == KindHostKeyConfirm {
			return "yes", true
		}
		return "s3cr3t", true
	})
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()

	// Wrong token must be rejected.
	if _, err := Query(broker.sock, "wrong-token", "password:"); err == nil {
		t.Fatal("expected unauthorized error for wrong token")
	}

	ans, err := Query(broker.sock, broker.token, "alice@host's password:")
	if err != nil {
		t.Fatal(err)
	}
	if ans != "s3cr3t" || gotPrompt.Kind != KindPassword {
		t.Fatalf("got answer=%q prompt=%+v", ans, gotPrompt)
	}
}
