GOLANGCI_LINT := github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
GOVULNCHECK   := golang.org/x/vuln/cmd/govulncheck@v1.11.0

.PHONY: help up down logs build test lint vuln check image

help: ## показать команды
	@awk -F ':.*## ' '/^[a-z]+:.*## / {printf "  make %-7s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

up: ## поднять базу, применить миграции и запустить сервис на :8080
	docker compose up --build --detach --wait

down: ## остановить; данные остаются в томе
	docker compose down

logs: ## логи сервиса
	docker compose logs --follow api

build: ## собрать bin/ledger
	CGO_ENABLED=0 go build -trimpath -o bin/ledger ./cmd/ledger

test: ## тесты с поиском гонок, нужен запущенный Docker
	go test -race ./...

lint: ## линтер, первый запуск собирает его несколько минут
	go run $(GOLANGCI_LINT) run

vuln: ## известные уязвимости
	go run $(GOVULNCHECK) ./...

check: test lint vuln ## всё, что проверяет CI, кроме образа

image: ## собрать образ Docker
	docker build -t ledger .
