.PHONY: build build-windows build-plugins build-plugins-windows package-plugins test test-plugins check run smoke bench clean

LDFLAGS ?= -s -w

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o sunbook ./cmd/sunbook

build-windows:
	@ver=$$(awk -F'"' '/^[[:space:]]*version[[:space:]]*=[[:space:]]*"/ {print $$2; exit}' cmd/sunbook/main.go); \
	go run ./cmd/winres --version "$$ver" --arch amd64 --out cmd/sunbook/rsrc_windows_amd64.syso; \
	trap 'rm -f cmd/sunbook/rsrc_windows_amd64.syso' EXIT; \
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o sunbook.exe ./cmd/sunbook

build-plugins:
	go run ./cmd/pluginpack build --output dist/plugins

build-plugins-windows:
	go run ./cmd/pluginpack build --os windows --arch amd64 --output dist/plugins-windows-amd64

package-plugins:
	go run ./cmd/pluginpack package --output dist/marketplace
	go run ./cmd/pluginpack verify-catalog \
		--catalog dist/marketplace/index-v2.json \
		--packages-dir dist/marketplace/packages \
		--checksums dist/marketplace/SHA256SUMS \
		--require-platforms darwin/arm64,darwin/amd64,linux/arm64,linux/amd64,windows/amd64,windows/arm64

run:
	go run ./cmd/sunbook .

test:
	go test ./...
	cd sdk/go && go test ./...
	cd plugins && go test ./...

test-plugins: build build-plugins
	cd sdk/go && go test -race ./... && go vet ./...
	cd plugins && go test -race ./... && go vet ./...
	for id in text-tools markdown-tools send-to-terminal system-monitor ai-explain ai-complete lsp-rust lsp-clangd lsp-java; do \
		./sunbook --check-plugin "dist/plugins/$$id"; \
	done

check:
	go test -race ./...
	go vet ./...
	cd sdk/go && go test -race ./... && go vet ./...
	cd plugins && go test -race ./... && go vet ./...

smoke: build
	python3 -m unittest discover -s scripts -p 'test_*.py'
	python3 scripts/smoke_tui.py ./sunbook
	python3 scripts/smoke_daemon.py ./sunbook
	python3 scripts/smoke_markdown_plugin.py ./sunbook
	python3 scripts/smoke_ai_explain_plugin.py ./sunbook
	python3 scripts/smoke_send_to_terminal_plugin.py ./sunbook
	python3 scripts/smoke_system_monitor_plugin.py ./sunbook

bench:
	go test ./internal/text ./internal/ui ./internal/editor -run '^$$' -bench 'Benchmark(EditLargeDocument|EditMaterializedSnapshot|DiagnosticRendering|MultiCursorRendering|SyntaxHighlight|ExplorerFilterTyping|QuickOpenTyping|TerminalOutput|DiskChecks|MetadataDiskChecks|MultiCursorTyping|ScatteredEditHistory|TypingLargeFile|BuiltinSearch)$$' -benchmem -count=5

clean:
	rm -f sunbook sunbook.exe cmd/sunbook/rsrc_windows_*.syso coverage.out
