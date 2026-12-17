.PHONY: proto lint test build tidy

proto:
	buf lint
	buf generate

lint:
	buf lint
	go vet ./...
	golangci-lint run ./...

test:
	go test -race -v ./...

build:
	go build ./...

tidy:
	go mod tidy
