# robo.db log analytics — build helper
#
# The binary is CGO-free (modernc.org/sqlite), so cross compiling for the
# robot's ARM board needs no toolchain:  make dist

GO      ?= go
BIN     := bin/logview
MODULE  := ./cmd/logview
DB      ?= assets/robo.db
ADDR    ?= :8080
CHROME  ?= chromium-browser
SMOKE_DB_PORT ?= 8099

.PHONY: run build test vet fmt lint tidy dist screenshot smoke clean

run: ## serve the dashboard (make run DB=other.db ADDR=:9000)
	$(GO) run $(MODULE) -db $(DB) -addr $(ADDR)

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "-s -w" -o $(BIN) $(MODULE)

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

lint: vet

tidy:
	$(GO) mod tidy

# smoke: drives the real dashboard in headless Chromium over the DevTools
# protocol (see scripts/smoke.mjs) — clicks chips, search, sessions, the detail
# drawer, drags the timeline and checks the CSV export and the URL state.
smoke: build
	@$(BIN) -db $(DB) -addr 127.0.0.1:$(SMOKE_DB_PORT) & SVR=$$!; \
	 $(CHROME) --headless=new --disable-gpu --no-sandbox --remote-debugging-port=9333 about:blank >/dev/null 2>&1 & CHR=$$!; \
	 sleep 2; \
	 BASE=http://127.0.0.1:$(SMOKE_DB_PORT) PORT=9333 node scripts/smoke.mjs; ST=$$?; \
	 kill $$SVR $$CHR 2>/dev/null; exit $$ST

# static binaries: the robot runs linux/arm64
dist:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -trimpath -ldflags "-s -w" -o dist/logview-linux-arm64 $(MODULE)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags "-s -w" -o dist/logview-linux-amd64 $(MODULE)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO) build -trimpath -ldflags "-s -w" -o dist/logview-darwin-arm64 $(MODULE)

screenshot: build ## needs a headless chromium
	@$(BIN) -db $(DB) -addr 127.0.0.1:$(SMOKE_DB_PORT) & SVR=$$!; \
	 sleep 1; \
	 $(CHROME) --headless=new --disable-gpu --no-sandbox --virtual-time-budget=15000 \
	   --window-size=1500,2650 --screenshot=docs/screenshot.png \
	   "http://127.0.0.1:$(SMOKE_DB_PORT)/" >/dev/null 2>&1; \
	 kill $$SVR 2>/dev/null

clean:
	rm -rf bin dist
