SHELL := /bin/sh

.PHONY: lint test test-integration dev backend-lint backend-test backend-test-integration agent-lint agent-test agent-test-integration frontend-lint frontend-test frontend-test-integration

lint: backend-lint agent-lint frontend-lint

test: backend-test agent-test frontend-test

test-integration: backend-test-integration agent-test-integration frontend-test-integration

dev:
	@echo "Run API:      go run ./backend/cmd/api"
	@echo "Run Agent:    go run ./agent/cmd/agent"
	@echo "Run Frontend: npm --prefix frontend run dev"

backend-lint:
	@unformatted=$$(gofmt -l $$(find backend -name '*.go' -type f)); \
	if [ -n "$$unformatted" ]; then \
		echo "backend files need gofmt:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi
	@cd backend && go vet ./...

backend-test:
	@cd backend && go test ./...

backend-test-integration:
	@cd backend && go test -tags=integration ./...

agent-lint:
	@unformatted=$$(gofmt -l $$(find agent -name '*.go' -type f)); \
	if [ -n "$$unformatted" ]; then \
		echo "agent files need gofmt:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi
	@cd agent && go vet ./...

agent-test:
	@cd agent && go test ./...

agent-test-integration:
	@cd agent && go test -tags=integration ./...

frontend-lint:
	@npm --prefix frontend run lint

.PHONY: install-lint
install-lint:
	@scripts/test-install.sh

frontend-test:
	@npm --prefix frontend run test

frontend-test-integration:
	@npm --prefix frontend run test:integration

.PHONY: doctor
doctor:
	@if [ "$${HOSTKIT_HOST_MODE:-$$(sed -n 's/^HOSTKIT_HOST_MODE=//p' .env 2>/dev/null)}" = container ]; then \
		docker compose -f docker-compose.yml -f docker-compose.standalone.yml exec -T backend hostkit-doctor; \
	else \
		go run ./backend/cmd/doctor; \
	fi

.PHONY: compose-standalone
compose-standalone:
	@scripts/compose-standalone.sh

.PHONY: cli mcp
cli:
	@mkdir -p bin
	@CGO_ENABLED=0 go build -trimpath -o bin/hostkit ./backend/cmd/hostkit

mcp:
	@mkdir -p bin
	@CGO_ENABLED=0 go build -trimpath -o bin/hostkit-mcp ./backend/cmd/hostkit-mcp
