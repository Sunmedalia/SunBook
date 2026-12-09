package sshclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"sunbook/internal/remote/protocol"
	"sunbook/internal/workspace"
)

const (
	maxPortForwardRules  = 32
	maxConnsPerForward   = 64
	maxTotalForwardConns = 96
	reconnectDialGrace   = 2 * time.Second
	portNotifyCoalesce   = 200 * time.Millisecond
)

type closeWriter interface {
	CloseWrite() error
}

type countingReader struct {
	r       io.Reader
	counter *atomic.Uint64
	onBytes func()
}

func (cr countingReader) Read(p []byte) (int, error) {
	n, err := cr.r.Read(p)
	if n > 0 {
		cr.counter.Add(uint64(n))
		if cr.onBytes != nil {
			cr.onBytes()
		}
	}
	return n, err
}

type portForwardRule struct {
	id        string
	targetKey string
	createdAt time.Time

	mu              sync.Mutex
	spec            workspace.PortForwardSpec
	ln              net.Listener
	actualLocalPort int
	fallbackPort    bool
	state           workspace.PortForwardState
	lastError       string
	lastErrorAt     time.Time
	conns           map[net.Conn]struct{}
	stopCh          chan struct{}
	stopped         bool
	lnWg            sync.WaitGroup
	connWg          sync.WaitGroup

	activeConns atomic.Int64
	totalConns  atomic.Uint64
	bytesIn     atomic.Uint64
	bytesOut    atomic.Uint64
}

func (r *portForwardRule) snapshot() workspace.PortForwardStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	localAddr := ""
	if r.actualLocalPort > 0 {
		localAddr = fmt.Sprintf("127.0.0.1:%d", r.actualLocalPort)
	}
	return workspace.PortForwardStatus{
		Spec:            r.spec,
		LocalAddr:       localAddr,
		ActualLocalPort: r.actualLocalPort,
		FallbackPort:    r.fallbackPort,
		State:           r.state,
		ActiveConns:     int(r.activeConns.Load()),
		TotalConns:      r.totalConns.Load(),
		BytesIn:         r.bytesIn.Load(),
		BytesOut:        r.bytesOut.Load(),
		LastError:       r.lastError,
		LastErrorAt:     r.lastErrorAt,
		CreatedAt:       r.createdAt,
	}
}

type portManager struct {
	rb *RemoteBackend

	mu                   sync.Mutex
	closed               bool
	seq                  uint64
	rules                map[string]*portForwardRule
	byTarget             map[string]*portForwardRule
	order                []string
	stateCh              chan struct{}
	onChange             func()
	notifyTimer          *time.Timer
	notifyPending        bool
	netDialUnsupported   bool
	listPortsUnsupported bool

	totalActiveConns atomic.Int64
}

func newPortManager(rb *RemoteBackend) *portManager {
	return &portManager{
		rb:       rb,
		rules:    make(map[string]*portForwardRule),
		byTarget: make(map[string]*portForwardRule),
		stateCh:  make(chan struct{}),
	}
}

func normalizePortForwardSpec(in workspace.PortForwardSpec) (workspace.PortForwardSpec, string, error) {
	if in.RemotePort < 1 || in.RemotePort > 65535 {
		return workspace.PortForwardSpec{}, "", fmt.Errorf("%w: remote port must be between 1 and 65535", workspace.ErrInvalidPortSpec)
	}
	if in.LocalPort < 0 || in.LocalPort > 65535 {
		return workspace.PortForwardSpec{}, "", fmt.Errorf("%w: local port must be between 0 and 65535", workspace.ErrInvalidPortSpec)
	}
	host := strings.TrimSpace(in.RemoteHost)
	if host == "" {
		host = "127.0.0.1"
	}
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if host == "" || len(host) > 253 || !utf8.ValidString(host) || strings.IndexFunc(host, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	}) >= 0 {
		return workspace.PortForwardSpec{}, "", fmt.Errorf("%w: invalid remote host %q", workspace.ErrInvalidPortSpec, in.RemoteHost)
	}
	proto := strings.ToLower(strings.TrimSpace(in.Protocol))
	switch proto {
	case "", "http", "https", "tcp":
	default:
		proto = "tcp"
	}
	if proto == "" {
		proto = "http"
	}
	src := in.Source
	if src == "" {
		src = workspace.PortSourceManual
	}
	out := workspace.PortForwardSpec{
		ID:            strings.TrimSpace(in.ID),
		Label:         strings.TrimSpace(in.Label),
		RemoteHost:    host,
		RemotePort:    in.RemotePort,
		LocalPort:     in.LocalPort,
		ExplicitLocal: in.ExplicitLocal && in.LocalPort > 0,
		Protocol:      proto,
		Source:        src,
	}
	targetKey := strings.ToLower(host) + ":" + strconv.Itoa(out.RemotePort)
	return out, targetKey, nil
}

const (
	winWSAEACCES     syscall.Errno = 10013
	winWSAEADDRINUSE syscall.Errno = 10048
)

func isLocalAddrInUseError(err error) bool {
	if errors.Is(err, syscall.EADDRINUSE) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) && runtime.GOOS == "windows" && errno == winWSAEADDRINUSE {
		return true
	}
	return false
}

func isLocalBindPermissionError(err error) bool {
	if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) || errors.Is(err, os.ErrPermission) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) && runtime.GOOS == "windows" && errno == winWSAEACCES {
		return true
	}
	return false
}

func classifyLocalBindError(port int, err error) error {
	if err == nil {
		return nil
	}
	if isLocalAddrInUseError(err) {
		return fmt.Errorf("127.0.0.1:%d: %w", port, workspace.ErrLocalPortInUse)
	}
	if isLocalBindPermissionError(err) {
		return fmt.Errorf("127.0.0.1:%d: %w", port, workspace.ErrLocalPortPermission)
	}
	return fmt.Errorf("bind 127.0.0.1:%d: %w", port, err)
}

// bindLocalLoopback binds strictly on IPv4 loopback (127.0.0.1) so forwarded
// remote services are never exposed to LAN interfaces.
func bindLocalLoopback(localPort, remotePort int, explicit bool) (net.Listener, int, bool, error) {
	if explicit && localPort > 0 {
		ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", localPort))
		if err != nil {
			return nil, 0, false, classifyLocalBindError(localPort, err)
		}
		return ln, ln.Addr().(*net.TCPAddr).Port, false, nil
	}
	preferred := localPort
	if preferred == 0 {
		preferred = remotePort
	}
	if preferred > 0 {
		ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", preferred))
		if err == nil {
			return ln, ln.Addr().(*net.TCPAddr).Port, false, nil
		}
		if !isLocalAddrInUseError(err) && !isLocalBindPermissionError(err) {
			return nil, 0, false, classifyLocalBindError(preferred, err)
		}
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, 0, false, classifyLocalBindError(0, err)
	}
	actual := ln.Addr().(*net.TCPAddr).Port
	fallback := preferred > 0 && actual != preferred
	return ln, actual, fallback, nil
}

func (pm *portManager) SetChangeListener(fn func()) {
	pm.mu.Lock()
	pm.onChange = fn
	pm.mu.Unlock()
}

func (pm *portManager) notifyChanged(immediate bool) {
	pm.mu.Lock()
	if pm.closed || pm.onChange == nil {
		pm.mu.Unlock()
		return
	}
	cb := pm.onChange
	if immediate {
		pm.notifyPending = false
		if pm.notifyTimer != nil {
			pm.notifyTimer.Stop()
			pm.notifyTimer = nil
		}
		pm.mu.Unlock()
		cb()
		return
	}
	if pm.notifyPending {
		pm.mu.Unlock()
		return
	}
	pm.notifyPending = true
	pm.notifyTimer = time.AfterFunc(portNotifyCoalesce, func() {
		pm.mu.Lock()
		if pm.closed {
			pm.notifyPending = false
			pm.notifyTimer = nil
			pm.mu.Unlock()
			return
		}
		pm.notifyPending = false
		pm.notifyTimer = nil
		fn := pm.onChange
		pm.mu.Unlock()
		if fn != nil {
			fn()
		}
	})
	pm.mu.Unlock()
}

func (pm *portManager) ForwardPort(raw workspace.PortForwardSpec) (workspace.PortForwardStatus, error) {
	spec, targetKey, err := normalizePortForwardSpec(raw)
	if err != nil {
		return workspace.PortForwardStatus{}, err
	}

	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		return workspace.PortForwardStatus{}, ErrRemoteDisconnected
	}
	if existing := pm.byTarget[targetKey]; existing != nil {
		snap := existing.snapshot()
		pm.mu.Unlock()
		return snap, workspace.ErrDuplicatePortForward
	}
	if len(pm.rules) >= maxPortForwardRules {
		pm.mu.Unlock()
		return workspace.PortForwardStatus{}, workspace.ErrPortForwardLimit
	}
	if pm.netDialUnsupported {
		pm.mu.Unlock()
		return workspace.PortForwardStatus{}, fmt.Errorf("remote server does not support port forwarding (net.dial): %w", workspace.ErrUnsupported)
	}
	pm.mu.Unlock()
	if spec.Source == workspace.PortSourceAuto && !pm.rb.SupportsCapability(protocol.CapNetDialOwnerV1) {
		return workspace.PortForwardStatus{}, workspace.ErrPortOwnerCheckUnsupported
	}

	ln, actualPort, fallback, bindErr := bindLocalLoopback(spec.LocalPort, spec.RemotePort, spec.ExplicitLocal)
	if bindErr != nil && spec.Source != workspace.PortSourceConfig {
		return workspace.PortForwardStatus{}, bindErr
	}

	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}
		return workspace.PortForwardStatus{}, ErrRemoteDisconnected
	}
	if existing := pm.byTarget[targetKey]; existing != nil {
		snap := existing.snapshot()
		pm.mu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}
		return snap, workspace.ErrDuplicatePortForward
	}
	if len(pm.rules) >= maxPortForwardRules {
		pm.mu.Unlock()
		if ln != nil {
			_ = ln.Close()
		}
		return workspace.PortForwardStatus{}, workspace.ErrPortForwardLimit
	}

	pm.seq++
	id := spec.ID
	if id == "" {
		id = fmt.Sprintf("pf-%d", pm.seq)
	}
	spec.ID = id
	state := workspace.PortStateActive
	lastErr := ""
	var lastErrAt time.Time
	if bindErr != nil {
		state = workspace.PortStateError
		lastErr = bindErr.Error()
		lastErrAt = time.Now()
	} else if pm.rb.ConnState() != workspace.StateConnected {
		state = workspace.PortStatePaused
		lastErr = "Waiting for SSH connection…"
		lastErrAt = time.Now()
	}

	rule := &portForwardRule{
		id:              id,
		targetKey:       targetKey,
		createdAt:       time.Now(),
		spec:            spec,
		ln:              ln,
		actualLocalPort: actualPort,
		fallbackPort:    fallback,
		state:           state,
		lastError:       lastErr,
		lastErrorAt:     lastErrAt,
		conns:           make(map[net.Conn]struct{}),
		stopCh:          make(chan struct{}),
	}
	pm.rules[id] = rule
	pm.byTarget[targetKey] = rule
	pm.order = append(pm.order, id)
	pm.mu.Unlock()

	if ln != nil {
		rule.lnWg.Add(1)
		go pm.acceptLoop(rule, ln)
	}
	if pm.rb.logs != nil {
		if bindErr != nil {
			pm.rb.logs.Add(fmt.Sprintf("Port forward failed (%s:%d): %v", spec.RemoteHost, spec.RemotePort, bindErr))
		} else {
			pm.rb.logs.Add(fmt.Sprintf("Forwarded 127.0.0.1:%d -> %s:%d", actualPort, spec.RemoteHost, spec.RemotePort))
		}
	}
	pm.notifyChanged(true)
	return rule.snapshot(), bindErr
}

func (pm *portManager) StopForward(id string) error {
	pm.mu.Lock()
	rule := pm.rules[id]
	if rule == nil {
		pm.mu.Unlock()
		return nil
	}
	delete(pm.rules, id)
	if pm.byTarget[rule.targetKey] == rule {
		delete(pm.byTarget, rule.targetKey)
	}
	for i, oid := range pm.order {
		if oid == id {
			pm.order = append(pm.order[:i], pm.order[i+1:]...)
			break
		}
	}
	pm.mu.Unlock()

	pm.stopRule(rule)
	if pm.rb.logs != nil {
		snap := rule.snapshot()
		pm.rb.logs.Add(fmt.Sprintf("Stopped port forward %s -> %s:%d", snap.LocalAddr, snap.Spec.RemoteHost, snap.Spec.RemotePort))
	}
	pm.notifyChanged(true)
	return nil
}

func (pm *portManager) StopAllForwards() {
	pm.mu.Lock()
	rules := make([]*portForwardRule, 0, len(pm.rules))
	for _, r := range pm.rules {
		rules = append(rules, r)
	}
	clear(pm.rules)
	clear(pm.byTarget)
	pm.order = nil
	pm.mu.Unlock()

	for _, r := range rules {
		pm.stopRule(r)
	}
	if len(rules) > 0 {
		pm.notifyChanged(true)
	}
}

func (pm *portManager) UpdateForwardLabel(id, label string) error {
	pm.mu.Lock()
	rule := pm.rules[id]
	pm.mu.Unlock()
	if rule == nil {
		return errors.New("forwarded port not found")
	}
	rule.mu.Lock()
	rule.spec.Label = strings.TrimSpace(label)
	rule.mu.Unlock()
	pm.notifyChanged(true)
	return nil
}

func (pm *portManager) RelocateForwardLocalPort(id string, localPort int, explicit bool) (workspace.PortForwardStatus, error) {
	if localPort < 0 || localPort > 65535 {
		return workspace.PortForwardStatus{}, fmt.Errorf("%w: local port must be between 0 and 65535", workspace.ErrInvalidPortSpec)
	}
	pm.mu.Lock()
	rule := pm.rules[id]
	pm.mu.Unlock()
	if rule == nil {
		return workspace.PortForwardStatus{}, errors.New("forwarded port not found")
	}

	rule.mu.Lock()
	remotePort := rule.spec.RemotePort
	oldPort := rule.actualLocalPort
	rule.mu.Unlock()

	if explicit && localPort > 0 && localPort == oldPort && rule.snapshot().State != workspace.PortStateError {
		return rule.snapshot(), nil
	}

	// Bind the replacement local listener BEFORE closing the existing one so a
	// bind conflict leaves the currently working forward untouched.
	newLn, actualPort, fallback, err := bindLocalLoopback(localPort, remotePort, explicit)
	if err != nil {
		return workspace.PortForwardStatus{}, err
	}

	rule.mu.Lock()
	if rule.stopped {
		rule.mu.Unlock()
		_ = newLn.Close()
		return workspace.PortForwardStatus{}, ErrRemoteDisconnected
	}
	oldLn := rule.ln
	oldConns := make([]net.Conn, 0, len(rule.conns))
	for c := range rule.conns {
		oldConns = append(oldConns, c)
	}
	rule.ln = newLn
	rule.actualLocalPort = actualPort
	rule.fallbackPort = fallback
	rule.spec.LocalPort = localPort
	rule.spec.ExplicitLocal = explicit && localPort > 0
	if pm.rb.ConnState() == workspace.StateConnected {
		rule.state = workspace.PortStateActive
		rule.lastError = ""
		rule.lastErrorAt = time.Time{}
	} else {
		rule.state = workspace.PortStatePaused
		rule.lastError = "Waiting for SSH reconnect…"
		rule.lastErrorAt = time.Now()
	}
	rule.mu.Unlock()

	if oldLn != nil {
		_ = oldLn.Close()
	}
	for _, c := range oldConns {
		_ = c.Close()
	}
	rule.lnWg.Add(1)
	go pm.acceptLoop(rule, newLn)
	pm.notifyChanged(true)
	return rule.snapshot(), nil
}

func (pm *portManager) RetryForward(id string) (workspace.PortForwardStatus, error) {
	pm.mu.Lock()
	rule := pm.rules[id]
	pm.mu.Unlock()
	if rule == nil {
		return workspace.PortForwardStatus{}, errors.New("forwarded port not found")
	}
	rule.mu.Lock()
	hasLn := rule.ln != nil
	localPort := rule.spec.LocalPort
	explicit := rule.spec.ExplicitLocal
	rule.mu.Unlock()
	if !hasLn {
		return pm.RelocateForwardLocalPort(id, localPort, explicit)
	}
	rule.mu.Lock()
	if !rule.stopped && pm.rb.ConnState() == workspace.StateConnected {
		rule.state = workspace.PortStateActive
		rule.lastError = ""
		rule.lastErrorAt = time.Time{}
	}
	rule.mu.Unlock()
	pm.notifyChanged(true)
	return rule.snapshot(), nil
}

func (pm *portManager) ListForwards() []workspace.PortForwardStatus {
	pm.mu.Lock()
	rules := make([]*portForwardRule, 0, len(pm.order))
	for _, id := range pm.order {
		if r := pm.rules[id]; r != nil {
			rules = append(rules, r)
		}
	}
	pm.mu.Unlock()

	out := make([]workspace.PortForwardStatus, 0, len(rules))
	for _, r := range rules {
		out = append(out, r.snapshot())
	}
	return out
}

func (pm *portManager) ActiveForwardCount() int {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	count := 0
	for _, r := range pm.rules {
		r.mu.Lock()
		if !r.stopped && (r.state == workspace.PortStateActive || r.state == workspace.PortStatePaused) {
			count++
		}
		r.mu.Unlock()
	}
	return count
}

func (pm *portManager) stopRule(rule *portForwardRule) {
	rule.mu.Lock()
	if rule.stopped {
		rule.mu.Unlock()
		return
	}
	rule.stopped = true
	rule.state = workspace.PortStateStopped
	close(rule.stopCh)
	ln := rule.ln
	rule.ln = nil
	conns := make([]net.Conn, 0, len(rule.conns))
	for c := range rule.conns {
		conns = append(conns, c)
	}
	clear(rule.conns)
	rule.mu.Unlock()

	if ln != nil {
		_ = ln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	// Wait for acceptLoop and all active connection bridge goroutines to unwind
	// so Go's netpoller executes syscall.Close on the listener and accepted FDs
	// before StopForward/Close returns.
	rule.lnWg.Wait()
	rule.connWg.Wait()
}

func (pm *portManager) onTransportLost() {
	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		return
	}
	close(pm.stateCh)
	pm.stateCh = make(chan struct{})
	rules := make([]*portForwardRule, 0, len(pm.rules))
	for _, r := range pm.rules {
		rules = append(rules, r)
	}
	pm.mu.Unlock()

	changed := false
	for _, r := range rules {
		r.mu.Lock()
		var conns []net.Conn
		if !r.stopped && r.ln != nil && r.state == workspace.PortStateActive {
			// Keep local net.Listener bound across transient disconnects so the
			// same 127.0.0.1:<actualLocalPort> resumes seamlessly after reconnect.
			r.state = workspace.PortStatePaused
			r.lastError = "Waiting for SSH reconnect…"
			r.lastErrorAt = time.Now()
			changed = true
		}
		for c := range r.conns {
			conns = append(conns, c)
		}
		r.mu.Unlock()
		for _, c := range conns {
			_ = c.Close()
		}
	}
	if changed {
		pm.notifyChanged(true)
	}
}

func (pm *portManager) onTransportConnected(caps map[string]bool) {
	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		return
	}
	// Reset capability/unsupported caches in case a slow-path reconnect upgraded the server.
	pm.netDialUnsupported = false
	pm.listPortsUnsupported = false
	close(pm.stateCh)
	pm.stateCh = make(chan struct{})
	supportsOwnerVerify := caps[protocol.CapNetDialOwnerV1]
	rules := make([]*portForwardRule, 0, len(pm.rules))
	var revokedAuto []*portForwardRule
	var keptOrder []string
	for _, id := range pm.order {
		r := pm.rules[id]
		if r == nil {
			continue
		}
		r.mu.Lock()
		isAuto := r.spec.Source == workspace.PortSourceAuto
		r.mu.Unlock()
		if isAuto && !supportsOwnerVerify {
			// Reconnected to a server that cannot verify dial-time ownership:
			// stop preserved auto-forwarded rules instead of resuming them, while
			// preserving manual/config rules for legacy compatibility.
			delete(pm.rules, id)
			if pm.byTarget[r.targetKey] == r {
				delete(pm.byTarget, r.targetKey)
			}
			revokedAuto = append(revokedAuto, r)
			continue
		}
		keptOrder = append(keptOrder, id)
		rules = append(rules, r)
	}
	pm.order = keptOrder
	pm.mu.Unlock()

	changed := len(revokedAuto) > 0
	for _, r := range revokedAuto {
		pm.stopRule(r)
		if pm.rb.logs != nil {
			snap := r.snapshot()
			pm.rb.logs.Add(fmt.Sprintf("Stopped auto-forwarded port %s -> %s:%d (server lacks %s)", snap.LocalAddr, snap.Spec.RemoteHost, snap.Spec.RemotePort, protocol.CapNetDialOwnerV1))
		}
	}
	for _, r := range rules {
		r.mu.Lock()
		if !r.stopped && r.ln != nil && r.state == workspace.PortStatePaused {
			r.state = workspace.PortStateActive
			r.lastError = ""
			r.lastErrorAt = time.Time{}
			changed = true
		}
		r.mu.Unlock()
	}
	if changed {
		pm.notifyChanged(true)
	}
}

func (pm *portManager) close() {
	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		return
	}
	pm.closed = true
	if pm.notifyTimer != nil {
		pm.notifyTimer.Stop()
		pm.notifyTimer = nil
	}
	pm.notifyPending = false
	close(pm.stateCh)
	rules := make([]*portForwardRule, 0, len(pm.rules))
	for _, r := range pm.rules {
		rules = append(rules, r)
	}
	clear(pm.rules)
	clear(pm.byTarget)
	pm.order = nil
	pm.mu.Unlock()

	for _, r := range rules {
		pm.stopRule(r)
	}
}

func (pm *portManager) waitForConnected(stopCh <-chan struct{}, grace time.Duration) bool {
	if pm.rb.ConnState() == workspace.StateConnected {
		return true
	}
	if pm.rb.ConnState() != workspace.StateReconnecting || grace <= 0 {
		return false
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	for {
		st := pm.rb.ConnState()
		if st == workspace.StateConnected {
			return true
		}
		if st != workspace.StateReconnecting {
			return false
		}
		pm.mu.Lock()
		closed := pm.closed
		ch := pm.stateCh
		pm.mu.Unlock()
		if closed {
			return false
		}
		select {
		case <-stopCh:
			return false
		case <-timer.C:
			return pm.rb.ConnState() == workspace.StateConnected
		case <-ch:
		}
	}
}

func (pm *portManager) acceptLoop(rule *portForwardRule, ln net.Listener) {
	defer rule.lnWg.Done()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			select {
			case <-rule.stopCh:
				return
			default:
				time.Sleep(10 * time.Millisecond)
				continue
			}
		}
		rule.connWg.Add(1)
		go pm.handleLocalConn(rule, conn)
	}
}

func (pm *portManager) handleLocalConn(rule *portForwardRule, localConn net.Conn) {
	defer rule.connWg.Done()
	rule.mu.Lock()
	if rule.stopped {
		rule.mu.Unlock()
		_ = localConn.Close()
		return
	}
	if int(rule.activeConns.Load()) >= maxConnsPerForward || int(pm.totalActiveConns.Load()) >= maxTotalForwardConns {
		rule.lastError = "too many concurrent forwarded connections"
		rule.lastErrorAt = time.Now()
		rule.mu.Unlock()
		_ = localConn.Close()
		pm.notifyChanged(false)
		return
	}
	rule.conns[localConn] = struct{}{}
	remoteAddr := net.JoinHostPort(rule.spec.RemoteHost, strconv.Itoa(rule.spec.RemotePort))
	requireSelfOwner := rule.spec.Source == workspace.PortSourceAuto
	ruleID := rule.id
	stopCh := rule.stopCh
	rule.mu.Unlock()

	rule.activeConns.Add(1)
	pm.totalActiveConns.Add(1)
	defer func() {
		_ = localConn.Close()
		rule.mu.Lock()
		delete(rule.conns, localConn)
		rule.mu.Unlock()
		rule.activeConns.Add(-1)
		pm.totalActiveConns.Add(-1)
		pm.notifyChanged(false)
	}()

	if !pm.waitForConnected(stopCh, reconnectDialGrace) {
		rule.mu.Lock()
		if !rule.stopped {
			rule.lastError = "remote SSH connection lost"
			rule.lastErrorAt = time.Now()
		}
		rule.mu.Unlock()
		pm.notifyChanged(false)
		return
	}

	dialCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	doneDial := make(chan struct{})
	go func() {
		select {
		case <-stopCh:
			cancel()
		case <-doneDial:
		}
	}()
	upstream, err := pm.rb.dialRemoteTCPWithOptions(dialCtx, "tcp", remoteAddr, requireSelfOwner)
	close(doneDial)
	cancel()

	if err != nil {
		if requireSelfOwner && (errors.Is(err, workspace.ErrPortOwnerCheckUnsupported) || errors.Is(err, os.ErrPermission)) {
			rule.mu.Lock()
			if !rule.stopped {
				rule.lastError = fmt.Sprintf("stopped auto-forward: %v", err)
				rule.lastErrorAt = time.Now()
			}
			rule.mu.Unlock()
			// Stop asynchronously so stopRule's connWg.Wait() does not deadlock on this goroutine.
			go func() { _ = pm.StopForward(ruleID) }()
			return
		}
		if errors.Is(err, workspace.ErrUnsupported) {
			pm.mu.Lock()
			pm.netDialUnsupported = true
			pm.mu.Unlock()
			rule.mu.Lock()
			if !rule.stopped {
				rule.state = workspace.PortStateError
				rule.lastError = "remote server does not support port forwarding (update remote sunbook)"
				rule.lastErrorAt = time.Now()
			}
			rule.mu.Unlock()
			pm.notifyChanged(true)
			return
		}
		rule.mu.Lock()
		if !rule.stopped {
			rule.lastError = fmt.Sprintf("remote %s: %v", remoteAddr, err)
			rule.lastErrorAt = time.Now()
		}
		rule.mu.Unlock()
		pm.notifyChanged(false)
		return
	}
	defer upstream.Close()

	select {
	case <-stopCh:
		return
	default:
	}

	rule.totalConns.Add(1)
	rule.mu.Lock()
	if !rule.stopped && rule.state == workspace.PortStateActive && rule.lastError != "" {
		rule.lastError = ""
		rule.lastErrorAt = time.Time{}
	}
	rule.mu.Unlock()
	pm.notifyChanged(false)

	var closeOnce sync.Once
	abortBoth := func() {
		closeOnce.Do(func() {
			_ = upstream.Close()
			_ = localConn.Close()
		})
	}

	bridgeDone := make(chan struct{})
	go func() {
		select {
		case <-stopCh:
			abortBoth()
		case <-bridgeDone:
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		src := countingReader{r: localConn, counter: &rule.bytesOut, onBytes: func() { pm.notifyChanged(false) }}
		_, err := io.Copy(upstream, src)
		if err != nil {
			abortBoth()
			return
		}
		if cw, ok := upstream.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		src := countingReader{r: upstream, counter: &rule.bytesIn, onBytes: func() { pm.notifyChanged(false) }}
		_, err := io.Copy(localConn, src)
		if err != nil {
			abortBoth()
			return
		}
		if cw, ok := localConn.(closeWriter); ok {
			_ = cw.CloseWrite()
		}
	}()
	wg.Wait()
	close(bridgeDone)
}

func (pm *portManager) SupportsPortDetection() bool {
	pm.mu.Lock()
	if pm.closed || pm.listPortsUnsupported {
		pm.mu.Unlock()
		return false
	}
	pm.mu.Unlock()
	return pm.rb.SupportsCapability(protocol.CapNetPortsV1)
}

func (pm *portManager) SupportsAutoForwardOwnerVerification() bool {
	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		return false
	}
	pm.mu.Unlock()
	return pm.rb.SupportsCapability(protocol.CapNetDialOwnerV1)
}

func (pm *portManager) ListRemoteListeningPorts(ctx context.Context, includeSystem bool) (workspace.RemotePortsSnapshot, error) {
	if !pm.SupportsPortDetection() {
		return workspace.RemotePortsSnapshot{}, workspace.ErrUnsupported
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	var res protocol.NetListPortsResult
	if err := pm.rb.rpc(ctx, protocol.MethodNetListPorts, protocol.NetListPortsParams{
		IncludeSystem: includeSystem,
	}, &res); err != nil {
		if errors.Is(err, workspace.ErrUnsupported) {
			pm.mu.Lock()
			pm.listPortsUnsupported = true
			pm.mu.Unlock()
		}
		return workspace.RemotePortsSnapshot{}, err
	}
	return workspace.RemotePortsSnapshot{
		Ports:   res.Ports,
		Source:  res.Source,
		Limited: res.Limited,
	}, nil
}
