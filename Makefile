VERSION ?= dev
LDFLAGS = -s -w -X brain/internal/version.Version=$(VERSION)

.PHONY: build release package clean

build:
	mkdir -p bin
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/brain ./cmd/brain
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/braind ./cmd/braind

release:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/brain-linux-amd64 ./cmd/brain
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/braind-linux-amd64 ./cmd/braind
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/brain-linux-arm64 ./cmd/brain
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/braind-linux-arm64 ./cmd/braind
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/brain-darwin-arm64 ./cmd/brain
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/braind-darwin-arm64 ./cmd/braind

package: release
	cd dist && for target in linux-amd64 linux-arm64 darwin-arm64; do tar -czf brain-$(VERSION)-$$target.tar.gz brain-$$target braind-$$target; done
	cd dist && shasum -a 256 brain-$(VERSION)-*.tar.gz > SHA256SUMS

clean:
	rm -rf bin dist
