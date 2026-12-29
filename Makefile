.PHONY: help up down restart status logs demo build web test clean

help up down restart status demo:
	@scripts/clipsync $@

# make logs, or make logs s=relay|daemon|tray
logs:
	@scripts/clipsync logs $(s)

build:
	go build -o bin/ ./cmd/...

web:
	cd web && pnpm install --frozen-lockfile && pnpm build

test:
	go vet ./...
	go test -race ./...
	cd web && pnpm install --frozen-lockfile && pnpm test && pnpm build

clean:
	rm -rf bin web/dist
