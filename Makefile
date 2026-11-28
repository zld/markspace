GO ?= go
BIN ?= /tmp/mediasync

.PHONY: all deps test build demo bad recover clean

all: test build

deps:
	$(GO) mod download

test:
	$(GO) test ./...

build:
	$(GO) build -o $(BIN) ./cmd/mediasync

demo: build
	rm -rf /tmp/ms-ok && $(BIN) demo --seed 17 --work /tmp/ms-ok

bad: build
	rm -rf /tmp/ms-bad && $(BIN) demo --seed 17 --corrupt truncate,index-duplicate,subtitle-offset --work /tmp/ms-bad

recover: build
	rm -rf /tmp/ms-recover
	$(BIN) demo --seed 17 --crash after-artifact --work /tmp/ms-recover || test $$? -eq 3
	$(BIN) demo --seed 17 --work /tmp/ms-recover

clean:
	rm -f $(BIN)
