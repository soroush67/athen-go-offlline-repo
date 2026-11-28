COMPOSE_DIR := deploy/compose
COMPOSE := docker compose -f $(COMPOSE_DIR)/docker-compose.yml --env-file $(COMPOSE_DIR)/.env

.PHONY: up down logs smoke shell-db build

up:
	@if [ ! -f $(COMPOSE_DIR)/.env ]; then \
		cp $(COMPOSE_DIR)/.env.example $(COMPOSE_DIR)/.env; \
		echo "Created $(COMPOSE_DIR)/.env from example — edit passwords before production use."; \
	fi
	$(COMPOSE) up -d --build

down:
	$(COMPOSE) down

logs:
	$(COMPOSE) logs -f

smoke:
	bash scripts/smoke-test.sh

shell-db:
	$(COMPOSE) exec postgres psql -U postgres -d repository

build:
	go build ./cmd/repository-manager/
