GO	= go

.PHONY: all build gen test clean

all:	test

gen:
	$(RM) go.mod go.sum
	$(GO) mod init github.com/ricardobranco777/go-libarchive
	$(GO) mod tidy

test:
	$(GO) test -v ./...
	$(GO) vet ./...
	cd examples && $(GO) vet ./...
	staticcheck ./...
	gofmt -s -l .
	golangci-lint run -D errcheck

clean:
	$(GO) clean -a
