# Load .env and export it to every command
-include .env
export

POSTGRES_USER := $(or $(POSTGRES_USER),postgres)

# Database in postgres-go that the app uses: taken from POSTGRES_URI (.../<db>?sslmode=...)
URI_DB := $(lastword $(subst /, ,$(firstword $(subst ?, ,$(POSTGRES_URI)))))
NEW_DB := $(or $(NEW_DB),$(URI_DB),mashi-go)

# Run every docker command on the ionos server
export DOCKER_CONTEXT ?= ionos

DB := postgres-go

# Old Kotlin database, installed directly on the VPS (not in Docker).
OLD_SSH := $(or $(OLD_SSH),root@212.227.161.11)
OLD_DB  := $(or $(OLD_DB),mashi)

.DEFAULT_GOAL := help
.PHONY: help check-env check-db cert up mashi-go down ps logs \
	    renew-test certs nginx-reload psql db-backup db-restore

help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(firstword $(MAKEFILE_LIST)) | \
	    awk 'BEGIN {FS = ":.*?## "}; {printf "  %-14s %s\n", $$1, $$2}'

check-env:
	@test -n "$(DOMAIN)" || (echo "DOMAIN missing in .env"; exit 1)
	@test -n "$(EMAIL)" || (echo "EMAIL missing in .env"; exit 1)

check-db:
	@test -n "$(POSTGRES_PASSWORD)" || (echo "POSTGRES_PASSWORD missing in .env"; exit 1)
	@case "$(POSTGRES_URI)" in postgres://*|postgresql://*) ;; \
	    *) echo "POSTGRES_URI missing or not postgres://"; exit 1;; esac

cert: check-env ## First-time certificate (run once, before "make up")
	docker run --rm -v /var/www:/var/www -v /var/log:/var/log alpine \
	    mkdir -p /var/www/certbot /var/log/letsencrypt
	-docker compose stop nginx
	-docker rm -f acme-tmp
	docker run -d --rm --name acme-tmp -p 80:80 \
	    -v /var/www/certbot:/usr/share/nginx/html:ro nginx:alpine
	docker run --rm \
	    -v /etc/letsencrypt:/etc/letsencrypt \
	    -v /var/www/certbot:/var/www/certbot \
	    certbot/certbot certonly --webroot -w /var/www/certbot \
	    -d $(DOMAIN) -d www.$(DOMAIN) \
	    -m $(EMAIL) --agree-tos --no-eff-email --non-interactive \
	    || (docker stop acme-tmp; exit 1)
	docker stop acme-tmp

up: check-env check-db ## Build and start everything
	docker compose up -d --build

mashi-go: check-db ## Rebuild and recreate only mashi-go
	docker compose up -d --build --force-recreate --no-deps mashi-go

down: ## Stop everything (data in /srv/mashi-go stays)
	docker compose down

ps: ## Container status
	docker compose ps

logs: ## Follow logs (s=mashi-go for one service)
	docker compose logs -f --tail=200 $(s)

renew-test: ## Dry-run certificate renewal
	docker exec certbot certbot renew --dry-run

certs: ## List certificates and expiry dates
	docker exec certbot certbot certificates

nginx-reload: ## Test config and reload nginx
	docker exec nginx sh -c 'nginx -t && nginx -s reload'

psql: ## Open psql
	docker exec -it $(DB) psql -U $(POSTGRES_USER) -d $(NEW_DB)

db-backup: ## Dump database to ./backups on this machine
	@mkdir -p backups
	docker exec $(DB) pg_dump -U $(POSTGRES_USER) -d $(NEW_DB) -Fc \
	    > backups/$(NEW_DB)-$(shell date +%Y%m%d-%H%M%S).dump

db-restore: ## Restore: make db-restore f=backups/<file>.dump
	@test -n "$(f)" || (echo "usage: make db-restore f=backups/<file>.dump"; exit 1)
	@read -p "Overwrite $(NEW_DB) with $(f)? [y/N] " a && [ "$$a" = y ]
	docker exec -i $(DB) pg_restore -U $(POSTGRES_USER) -d $(NEW_DB) \
	    --clean --if-exists --no-owner < $(f)

export-users: ## Save the old users (id, wallet) to backups/users-<date>.csv on this machine
	@mkdir -p backups
	ssh $(OLD_SSH) "LC_ALL=C.UTF-8 sudo -u postgres psql -d $(OLD_DB) -v ON_ERROR_STOP=1 \
	    -c 'COPY (SELECT id, wallet FROM users ORDER BY id) TO STDOUT WITH CSV HEADER'" \
	    > backups/users-$(shell date +%Y%m%d-%H%M%S).csv
	@echo "Saved $$(ls -t backups/users-*.csv | head -1) ($$(($$(wc -l < $$(ls -t backups/users-*.csv | head -1)) - 1)) users)"

migrate-users: ## Copy users (id, wallet) from the old VPS Postgres into postgres-go
	@test -n "$(OLD_SSH)" || (echo "Set OLD_SSH=user@host"; exit 1)
	@echo "From $(OLD_SSH) database $(OLD_DB) to $(DB)/$(NEW_DB)"
	@docker exec $(DB) psql -U $(POSTGRES_USER) -d postgres -tAc \
	    "SELECT 1 FROM pg_database WHERE datname = '$(NEW_DB)'" | grep -q 1 \
	    || (echo "Creating database $(NEW_DB) in $(DB)"; docker exec $(DB) createdb -U $(POSTGRES_USER) $(NEW_DB))
	ssh $(OLD_SSH) "LC_ALL=C.UTF-8 sudo -u postgres psql -d $(OLD_DB) -v ON_ERROR_STOP=1 \
	    -c 'COPY (SELECT id, wallet FROM users ORDER BY id) TO STDOUT WITH CSV'" \
	| docker exec -i $(DB) psql -U $(POSTGRES_USER) -d $(NEW_DB) -v ON_ERROR_STOP=1 \
	    -c "CREATE TABLE IF NOT EXISTS users (id BIGINT PRIMARY KEY, wallet VARCHAR(128) NOT NULL UNIQUE)" \
	    -c "CREATE TEMP TABLE users_import (id BIGINT, wallet VARCHAR(128))" \
	    -c "\\copy users_import FROM PSTDIN WITH CSV" \
	    -c "INSERT INTO users (id, wallet) SELECT id, wallet FROM users_import ON CONFLICT DO NOTHING" \
	    -c "SELECT (SELECT count(*) FROM users_import) AS read_from_old, (SELECT count(*) FROM users) AS now_in_new"