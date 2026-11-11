.PHONY: test test-go test-dashboard lint up down kind-up kind-down smoke smoke-kind

# Go tests that need Postgres read TEST_DATABASE_URL and skip without it:
#   docker run -d -p 5437:5432 -e POSTGRES_USER=ota -e POSTGRES_PASSWORD=ota -e POSTGRES_DB=ota_test postgres:16-alpine
#   export TEST_DATABASE_URL=postgres://ota:ota@localhost:5437/ota_test
test: test-go test-dashboard

test-go:
	cd controller && go test -race ./...
	cd fleet-sim && go test -race ./...

test-dashboard:
	cd dashboard && npm test

lint:
	cd controller && test -z "$$(gofmt -l .)" && go vet ./... && golangci-lint run ./...
	cd fleet-sim && test -z "$$(gofmt -l .)" && go vet ./... && golangci-lint run ./...
	cd dashboard && npm run typecheck

up:
	docker compose up --build -d

down:
	docker compose down

kind-up:
	./scripts/kind-up.sh

kind-down:
	./scripts/kind-down.sh

smoke:
	BASE_URL=http://localhost:8085 ./scripts/smoke-test.sh

smoke-kind:
	BASE_URL=http://localhost:8086 KIND=1 ./scripts/smoke-test.sh
