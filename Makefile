.DEFAULT_GOAL := build-all
.PHONY: frontend-install frontend-build build-master build-agent build-all test docker-build clean

VERSION ?= dev
IMAGE ?= ghcr.io/j2026-dev/auto_backup
LDFLAGS := -ldflags "-s -w -X main.version=$(VERSION)"

frontend-install:
	cd web && npm ci

web/node_modules/.package-lock.json: web/package.json web/package-lock.json
	$(MAKE) frontend-install

frontend-build: web/node_modules/.package-lock.json
	cd web && npm run build

build-master: frontend-build
	CGO_ENABLED=0 go build $(LDFLAGS) -o bin/auto_backup-master ./cmd/master

build-agent:
	CGO_ENABLED=0 go build $(LDFLAGS) -o bin/auto_backup-agent ./cmd/agent

build-all: build-master build-agent

test:
	go test ./... -v -race -count=1

docker-build:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest -f build/Dockerfile .

clean:
	rm -rf bin/
	go clean -cache -testcache
