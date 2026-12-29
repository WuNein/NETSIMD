.PHONY: build build-daemon build-agent test race vet clean

BIN_DIR := bin

build: build-daemon build-agent

build-daemon:
	@mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/netsimd ./cmd/netsimd

build-agent:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -o $(BIN_DIR)/netsim-nic-agent ./cmd/netsim-nic-agent

vet:
	go vet ./...

test:
	go test -count=1 ./...

race:
	go test -race -count=1 ./internal/... ./scripts/redirect/guest

clean:
	rm -rf $(BIN_DIR)
