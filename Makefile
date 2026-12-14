.PHONY: check fmt lint test build db db-stop testbed-db demo

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
PKG := github.com/nahoomg/raceproof
LDFLAGS := -X $(PKG)/internal/cli.version=$(VERSION) -X $(PKG)/internal/cli.commit=$(COMMIT)

check: lint test

fmt:
	golangci-lint fmt

lint:
	golangci-lint run

test:
	RACEPROOF_REQUIRE_DB=1 go test -race -count=1 ./...

build:
	go build -ldflags "$(LDFLAGS)" -o bin/raceproof ./cmd/raceproof

db:
	docker start raceproof-pg >/dev/null 2>&1 || docker run -d --name raceproof-pg -p 55432:5432 -e POSTGRES_PASSWORD=postgres postgres:19 >/dev/null
	until docker exec raceproof-pg pg_isready -U postgres >/dev/null 2>&1; do sleep 0.5; done

db-stop:
	docker rm -f raceproof-pg >/dev/null 2>&1 || true

testbed-db:
	docker exec raceproof-pg psql -U postgres -qc 'DROP DATABASE IF EXISTS raceproof_dev' -c 'CREATE DATABASE raceproof_dev'
	docker exec -i raceproof-pg psql -U postgres -q -d raceproof_dev < internal/testbed/schema.sql

demo: build
	./bin/raceproof demo --db postgres://postgres:postgres@127.0.0.1:55432/postgres
