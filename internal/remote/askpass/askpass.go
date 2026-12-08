// Package askpass bridges OpenSSH interactive authentication prompts
// (passwords, key passphrases, 2FA OTPs, and host-key confirmations) back to
// SunBook's TUI via a local owner-only Unix domain socket and random token.
package askpass

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	EnvSocket = "SUNBOOK_ASKPASS_SOCK"
	EnvToken  = "SUNBOOK_ASKPASS_TOKEN"
)

// Kind classifies an OpenSSH askpass prompt for UI presentation.
type Kind string

const (
	KindPassword       Kind = "password"
	KindPassphrase     Kind = "passphrase"
	KindHostKeyConfirm Kind = "hostkey"
	KindGeneric        Kind = "generic"
)

// Prompt describes an authentication challenge received from OpenSSH.
type Prompt struct {
	Text   string
	Kind   Kind
	Secret bool
}

// ClassifyPrompt inspects an OpenSSH prompt string to choose secret vs confirm UI.
func ClassifyPrompt(prompt string) Prompt {
	lower := strings.ToLower(prompt)
	switch {
	case strings.Contains(lower, "continue connecting") ||
		strings.Contains(lower, "(yes/no") ||
		strings.Contains(lower, "authenticity of host"):
		return Prompt{Text: prompt, Kind: KindHostKeyConfirm, Secret: false}
	case strings.Contains(lower, "passphrase"):
		return Prompt{Text: prompt, Kind: KindPassphrase, Secret: true}
	case strings.Contains(lower, "password") ||
		strings.Contains(lower, "verification code") ||
		strings.Contains(lower, "one-time") ||
		strings.Contains(lower, "otp") ||
		strings.Contains(lower, "pin"):
		return Prompt{Text: prompt, Kind: KindPassword, Secret: true}
	default:
		return Prompt{Text: prompt, Kind: KindGeneric, Secret: true}
	}
}

// Handler answers an interactive SSH prompt. Returning accepted=false cancels auth.
type Handler func(ctx context.Context, p Prompt) (answer string, accepted bool)

type requestPayload struct {
	Token  string `json:"token"`
	Prompt string `json:"prompt"`
}

type responsePayload struct {
	Accepted bool   `json:"accepted"`
	Answer   string `json:"answer,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Broker listens on a private Unix socket while an SSH process runs.
type Broker struct {
	dir     string
	sock    string
	token   string
	exe     string
	ln      net.Listener
	handler Handler
	ctx     context.Context
	cancel  context.CancelFunc
	once    sync.Once
}

// StartBroker starts a temporary local askpass broker using exe as SSH_ASKPASS.
func StartBroker(parent context.Context, exe string, handler Handler) (*Broker, error) {
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return nil, fmt.Errorf("resolve sunbook executable: %w", err)
		}
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(raw[:])

	var (
		dir  string
		sock string
		ln   net.Listener
		err  error
	)
	if runtime.GOOS == "windows" {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		sock = "tcp://" + ln.Addr().String()
	} else {
		dir, err = os.MkdirTemp("", "sb-ap-")
		if err != nil {
			return nil, err
		}
		_ = os.Chmod(dir, 0700)
		sock = filepath.Join(dir, "ap.sock")
		ln, err = net.Listen("unix", sock)
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
		_ = os.Chmod(sock, 0600)
	}

	ctx, cancel := context.WithCancel(parent)
	b := &Broker{
		dir:     dir,
		sock:    sock,
		token:   token,
		exe:     exe,
		ln:      ln,
		handler: handler,
		ctx:     ctx,
		cancel:  cancel,
	}
	go b.serve()
	return b, nil
}

// Env returns environment variables that instruct OpenSSH to delegate prompts to b.
func (b *Broker) Env() []string {
	if b == nil {
		return nil
	}
	return []string{
		"SSH_ASKPASS=" + b.exe,
		"SSH_ASKPASS_REQUIRE=force",
		"DISPLAY=sunbook:0",
		EnvSocket + "=" + b.sock,
		EnvToken + "=" + b.token,
	}
}

// Close shuts down the broker and removes its temporary socket directory.
func (b *Broker) Close() {
	if b == nil {
		return
	}
	b.once.Do(func() {
		b.cancel()
		_ = b.ln.Close()
		if b.dir != "" {
			_ = os.RemoveAll(b.dir)
		}
	})
}

func (b *Broker) serve() {
	for {
		conn, err := b.ln.Accept()
		if err != nil {
			return
		}
		go b.handleConn(conn)
	}
}

func (b *Broker) handleConn(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))

	var req requestPayload
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		return
	}
	if subtle.ConstantTimeCompare([]byte(req.Token), []byte(b.token)) != 1 {
		_ = json.NewEncoder(conn).Encode(responsePayload{Accepted: false, Error: "unauthorized"})
		return
	}
	if b.handler == nil {
		_ = json.NewEncoder(conn).Encode(responsePayload{Accepted: false, Error: "no askpass handler"})
		return
	}
	answer, accepted := b.handler(b.ctx, ClassifyPrompt(req.Prompt))
	_ = json.NewEncoder(conn).Encode(responsePayload{Accepted: accepted, Answer: answer})
}

// IsHelperProcess reports whether the current process was re-exec'd by OpenSSH
// as an SSH_ASKPASS helper.
func IsHelperProcess() bool {
	return os.Getenv(EnvSocket) != "" && os.Getenv(EnvToken) != ""
}

// RunHelper executes the SSH_ASKPASS helper protocol, printing the answer to
// stdout and returning exit code 0 on accept or 1 on cancel/error.
func RunHelper(args []string) int {
	sock := os.Getenv(EnvSocket)
	token := os.Getenv(EnvToken)
	if sock == "" || token == "" {
		return 1
	}
	prompt := strings.Join(args, " ")
	answer, err := Query(sock, token, prompt)
	if err != nil {
		return 1
	}
	_, _ = fmt.Fprintln(os.Stdout, answer)
	return 0
}

// Query dials a running Broker socket and exchanges one askpass prompt/response.
func Query(sock, token, prompt string) (string, error) {
	network, addr := "unix", sock
	if tcpAddr, ok := strings.CutPrefix(sock, "tcp://"); ok {
		network, addr = "tcp", tcpAddr
	}
	conn, err := net.DialTimeout(network, addr, 5*time.Second)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Minute))

	if err := json.NewEncoder(conn).Encode(requestPayload{Token: token, Prompt: prompt}); err != nil {
		return "", err
	}
	var resp responsePayload
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return "", err
	}
	if !resp.Accepted {
		if resp.Error != "" {
			return "", errors.New(resp.Error)
		}
		return "", errors.New("authentication cancelled")
	}
	return resp.Answer, nil
}
