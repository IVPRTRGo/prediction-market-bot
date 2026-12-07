.PHONY: build test lint sim live

build:
	go build -o bin/pmbot ./cmd/pmbot

test:
	go test -race -count=1 ./...

lint:
	go vet ./...
	gofmt -l . | (! grep .)

sim:
	go run ./cmd/pmbot -feed sim

live:
	go run ./cmd/pmbot -feed polymarket
