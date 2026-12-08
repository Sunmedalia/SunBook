package sshclient

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
)

type muxAddr string

func (a muxAddr) Network() string { return "tcp" }
func (a muxAddr) String() string  { return string(a) }

// muxNetConn adapts a multiplexed remote stream to net.Conn for http.Transport
// and CONNECT tunneling.
type muxNetConn struct {
	stream *mux.Stream
	remote string
}

func (c *muxNetConn) Read(p []byte) (int, error)  { return c.stream.Read(p) }
func (c *muxNetConn) Write(p []byte) (int, error) { return c.stream.Write(p) }
func (c *muxNetConn) Close() error {
	if c.stream.IsBothClosed() {
		return c.stream.Close()
	}
	return c.stream.Reset()
}
func (c *muxNetConn) CloseWrite() error                { return c.stream.CloseWrite() }
func (c *muxNetConn) LocalAddr() net.Addr              { return muxAddr("sunbook-local") }
func (c *muxNetConn) RemoteAddr() net.Addr             { return muxAddr(c.remote) }
func (c *muxNetConn) SetDeadline(time.Time) error      { return nil }
func (c *muxNetConn) SetReadDeadline(time.Time) error  { return nil }
func (c *muxNetConn) SetWriteDeadline(time.Time) error { return nil }

func (r *RemoteBackend) dialRemoteTCP(ctx context.Context, network, address string) (net.Conn, error) {
	return r.dialRemoteTCPWithOptions(ctx, network, address, false)
}

func (r *RemoteBackend) dialRemoteTCPWithOptions(ctx context.Context, network, address string, requireOwnedBySelf bool) (net.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st, conn, err := r.openStreamWithConnForDial(requireOwnedBySelf)
	if err != nil {
		return nil, err
	}
	if network == "" {
		network = "tcp"
	}
	var res protocol.BoolResult
	if err := rpcOnConn(ctx, conn, protocol.MethodNetDial, protocol.NetDialParams{
		StreamID:           st.ID(),
		Network:            network,
		Address:            address,
		RequireOwnedBySelf: requireOwnedBySelf,
	}, &res); err != nil {
		_ = st.Reset()
		return nil, err
	}
	return &muxNetConn{stream: st, remote: address}, nil
}

// remoteProxy is a localhost-only authenticated HTTP + CONNECT proxy backed by
// RemoteBackend's net.dial RPC so local network-permitted plugins can opt into
// reaching remote loopback (e.g. Ollama/vLLM) or intranet endpoints via SSH.
type remoteProxy struct {
	rb        *RemoteBackend
	ln        net.Listener
	srv       *http.Server
	transport *http.Transport
	authHdr   string
	proxyURL  string
}

func startRemoteProxy(rb *RemoteBackend) (*remoteProxy, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, fmt.Errorf("generate remote proxy token: %w", err)
	}
	token := hex.EncodeToString(raw[:])
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen local remote proxy: %w", err)
	}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return rb.dialRemoteTCP(ctx, network, addr)
		},
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     60 * time.Second,
	}
	p := &remoteProxy{
		rb:        rb,
		ln:        ln,
		transport: tr,
		authHdr:   "Basic " + base64.StdEncoding.EncodeToString([]byte("sunbook:"+token)),
		proxyURL:  "http://sunbook:" + token + "@" + ln.Addr().String(),
	}
	p.srv = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = p.srv.Serve(ln)
	}()
	return p, nil
}

func (p *remoteProxy) close() {
	if p == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	_ = p.srv.Shutdown(ctx)
	cancel()
	_ = p.ln.Close()
	p.transport.CloseIdleConnections()
}

func (p *remoteProxy) authorized(req *http.Request) bool {
	got := req.Header.Get("Proxy-Authorization")
	if len(got) != len(p.authHdr) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(p.authHdr)) == 1
}

func (p *remoteProxy) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !p.authorized(req) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="SunBook Remote Proxy"`)
		http.Error(w, "Proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	if req.Method == http.MethodConnect {
		p.handleConnect(w, req)
		return
	}
	p.handleHTTP(w, req)
}

func (p *remoteProxy) handleConnect(w http.ResponseWriter, req *http.Request) {
	target := strings.TrimSpace(req.Host)
	if target == "" {
		http.Error(w, "missing CONNECT target", http.StatusBadRequest)
		return
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "443")
	}
	upstream, err := p.rb.dialRemoteTCP(req.Context(), "tcp", target)
	if err != nil {
		http.Error(w, "remote dial failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upstream.Close()
		http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, bufRW, err := hj.Hijack()
	if err != nil {
		_ = upstream.Close()
		return
	}
	if _, err := clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = upstream.Close()
		_ = clientConn.Close()
		return
	}
	var src io.Reader = clientConn
	if bufRW != nil && bufRW.Reader.Buffered() > 0 {
		src = io.MultiReader(bufRW.Reader, clientConn)
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(upstream, src)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(clientConn, upstream)
		done <- struct{}{}
	}()
	<-done
	_ = upstream.Close()
	_ = clientConn.Close()
}

var hopByHopHeaders = []string{
	"Connection",
	"Keep-Alive",
	"Proxy-Authenticate",
	"Proxy-Authorization",
	"Proxy-Connection",
	"Te",
	"Trailer",
	"Transfer-Encoding",
	"Upgrade",
}

func (p *remoteProxy) handleHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL == nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") || req.URL.Host == "" {
		http.Error(w, "proxy request requires absolute http(s) URL", http.StatusBadRequest)
		return
	}
	outURL := &url.URL{
		Scheme:   req.URL.Scheme,
		Host:     req.URL.Host,
		Path:     req.URL.Path,
		RawPath:  req.URL.RawPath,
		RawQuery: req.URL.RawQuery,
	}
	outReq, err := http.NewRequestWithContext(req.Context(), req.Method, outURL.String(), req.Body)
	if err != nil {
		http.Error(w, "invalid proxy request", http.StatusBadRequest)
		return
	}
	outReq.Header = req.Header.Clone()
	for _, h := range hopByHopHeaders {
		outReq.Header.Del(h)
	}
	outReq.ContentLength = req.ContentLength
	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		http.Error(w, "remote request failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	dst := w.Header()
	for k, vals := range resp.Header {
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
	for _, h := range hopByHopHeaders {
		dst.Del(h)
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// RemoteProxyURL lazily starts and returns the authenticated local proxy URL
// tunneling HTTP/CONNECT traffic through the connected SSH server.
func (r *RemoteBackend) RemoteProxyURL(_ context.Context) (string, error) {
	r.mu.RLock()
	closed := r.closed
	r.mu.RUnlock()
	if closed {
		return "", ErrRemoteDisconnected
	}
	r.proxyMu.Lock()
	defer r.proxyMu.Unlock()
	r.mu.RLock()
	closed = r.closed
	r.mu.RUnlock()
	if closed {
		return "", ErrRemoteDisconnected
	}
	if r.proxy != nil {
		return r.proxy.proxyURL, nil
	}
	prx, err := startRemoteProxy(r)
	if err != nil {
		return "", err
	}
	r.proxy = prx
	return prx.proxyURL, nil
}
