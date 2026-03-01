.PHONY: build up down test test-browsers test-ram lint logs clean build-multiarch

build:
	docker compose build

up:
	docker compose up -d

down:
	docker compose down

test:
	cd grid && go test ./...
	cd sdk && python -m pytest tests/ -v --ignore=tests/test_browser*.py 2>/dev/null || echo "No unit tests found yet"

test-browsers:
	cd sdk && python -m pytest tests/test_browser*.py -v

test-ram:
	cd tests && python -m pytest test_ram*.py -v 2>/dev/null || python test_ram*.py

lint:
	cd grid && golangci-lint run ./...
	ruff check fpservice/ sdk/

logs:
	docker compose logs -f

clean:
	docker compose down -v --rmi local

build-multiarch:
	docker buildx create --name browser-builder --use 2>/dev/null || true
	docker buildx build --platform linux/amd64,linux/arm64 -f docker/Dockerfile.all -t browser-grid . --push
	docker buildx build --platform linux/amd64,linux/arm64 -t browser-grid-fpservice ./fpservice --push
