.PHONY: all build test vet fmt docker clean

BINARY  := bin/bura-mcp
IMAGE   := bura-mcp:latest
LDFLAGS := -s -w

all: vet test build

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY) ./cmd/bura-mcp

test:
	go test ./...

vet:
	go vet ./...

fmt:
	gofmt -w ./cmd ./internal

docker:
	docker build -t $(IMAGE) .

clean:
	rm -rf bin