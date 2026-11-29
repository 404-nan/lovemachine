build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" ./cmd/love

test:
	go test -race ./...

vet:
	go vet ./...

check: vet test build
