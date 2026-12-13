BINARY := bin/proxyctl

.PHONY: build test fmt check package

build:
	mkdir -p bin
	go build -trimpath -o $(BINARY) ./cmd/proxyctl

test:
	go test ./...

fmt:
	gofmt -w ./cmd ./internal

check:
	bash -n install-proxy.sh
	bash -n merge-nodes.sh
	go test ./...
	go vet ./...

package:
	bash scripts/package-archive.sh --clean-output
	$(MAKE) check
	$(MAKE) build
	bash scripts/package-archive.sh
