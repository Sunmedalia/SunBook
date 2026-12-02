package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"
)

// wasmMemoryLimitPages caps linear memory at 1024 * 64 KiB = 64 MiB per call.
const wasmMemoryLimitPages = 1024

// MaxWasmModuleBytes bounds compiled module size inside a plugin package.
const MaxWasmModuleBytes = 32 * 1024 * 1024

var sharedWasmCache = wazero.NewCompilationCache()

type wasmWorker struct {
	entry   Entry
	rt      wazero.Runtime
	module  wazero.CompiledModule
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	readErr chan error
	log     boundedLog
	seq     atomic.Uint64
	once    sync.Once
}

func startWasmWorker(entry Entry) (*wasmWorker, error) {
	current, err := ReadManifest(entry.Directory)
	if err != nil {
		return nil, fmt.Errorf("plugin package verification failed: %w", err)
	}
	if current.Fingerprint != entry.Fingerprint {
		return nil, errors.New("plugin package changed; refresh and review it before running")
	}
	modPath := filepath.Join(entry.Directory, filepath.FromSlash(entry.Manifest.Module))
	f, err := openPluginFile(modPath)
	if err != nil {
		return nil, fmt.Errorf("open wasm module: %w", err)
	}
	wasmBytes, readErr := io.ReadAll(io.LimitReader(f, MaxWasmModuleBytes+1))
	_ = f.Close()
	if readErr != nil {
		return nil, fmt.Errorf("read wasm module: %w", readErr)
	}
	if len(wasmBytes) > MaxWasmModuleBytes {
		return nil, errors.New("wasm module exceeds 32 MiB")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cfg := wazero.NewRuntimeConfig().
		WithCompilationCache(sharedWasmCache).
		WithMemoryLimitPages(wasmMemoryLimitPages).
		WithCloseOnContextDone(true)
	rt := wazero.NewRuntimeWithConfig(ctx, cfg)
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, rt); err != nil {
		_ = rt.Close(context.Background())
		cancel()
		return nil, fmt.Errorf("instantiate WASI preview1: %w", err)
	}
	compiled, err := rt.CompileModule(ctx, wasmBytes)
	if err != nil {
		_ = rt.Close(context.Background())
		cancel()
		return nil, fmt.Errorf("compile wasm module: %w", err)
	}
	w := &wasmWorker{
		entry:   entry,
		rt:      rt,
		module:  compiled,
		ctx:     ctx,
		cancel:  cancel,
		done:    make(chan struct{}),
		readErr: make(chan error, 1),
	}
	return w, nil
}

type limitedWriter struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.limit {
		l.over = true
		return 0, errors.New("plugin stdout exceeds 4 MiB message limit")
	}
	return l.buf.Write(p)
}

func (w *wasmWorker) call(ctx context.Context, method string, params, out any) error {
	id := w.seq.Add(1)
	rawReq, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}
	rawReq = append(rawReq, '\n')

	callCtx, cancel := context.WithCancel(ctx)
	stopParent := context.AfterFunc(w.ctx, cancel)
	defer func() {
		stopParent()
		cancel()
	}()

	var stdout limitedWriter
	stdout.limit = MaxMessage

	// Instantiate with zero mounted filesystem (WithFS not called) and zero
	// network capabilities; only clean stdin/stdout/stderr and minimal env.
	modCfg := wazero.NewModuleConfig().
		WithName("").
		WithArgs(w.entry.Manifest.ID).
		WithEnv("SUNBOOK_PLUGIN_API", "1").
		WithStdin(bytes.NewReader(rawReq)).
		WithStdout(&stdout).
		WithStderr(&w.log).
		WithSysWalltime().
		WithSysNanotime().
		WithSysNanosleep()

	inst, err := w.rt.InstantiateModule(callCtx, w.module, modCfg)
	if inst != nil {
		_ = inst.Close(context.Background())
	}
	if err != nil {
		var exitErr *sys.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 0 {
			err = nil
		}
	}
	if stdout.over {
		return errors.New("plugin response exceeds 4 MiB")
	}
	if err != nil {
		if callCtx.Err() != nil {
			return callCtx.Err()
		}
		return fmt.Errorf("wasm plugin execution failed: %w", err)
	}

	line := bytes.TrimSpace(stdout.buf.Bytes())
	if idx := bytes.IndexByte(line, '\n'); idx >= 0 {
		line = bytes.TrimSpace(line[:idx])
	}
	if len(line) == 0 {
		return errors.New("wasm plugin produced no JSON-RPC response")
	}
	var resp response
	if err := json.Unmarshal(line, &resp); err != nil {
		return fmt.Errorf("invalid wasm JSON-RPC response: %w", err)
	}
	if resp.JSONRPC != "2.0" || resp.ID != id {
		return errors.New("mismatched wasm JSON-RPC response")
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("invalid wasm result payload: %w", err)
		}
	}
	return nil
}

func (w *wasmWorker) ping(ctx context.Context) error {
	return w.call(ctx, "ping", map[string]any{}, nil)
}

func (w *wasmWorker) stop() {
	w.once.Do(func() {
		w.cancel()
		if w.rt != nil {
			_ = w.rt.Close(context.Background())
		}
		close(w.done)
	})
}

func (w *wasmWorker) doneChan() <-chan struct{} { return w.done }
func (w *wasmWorker) faultChan() <-chan error   { return w.readErr }
func (w *wasmWorker) logString() string         { return w.log.String() }
