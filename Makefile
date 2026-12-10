include .env
export

.PHONY: ctx check-env cert up down restart renew-test certs logs

# Always switch to the ionos Docker context first
ctx:
	docker context use ionos

check-env:
	@test -n "$(DOMAIN)" || (echo "DOMAIN missing in .env"; exit 1)
	@test -n "$(EMAIL)" || (echo "EMAIL missing in .env"; exit 1)

# First-time certificate issuance (run once, before "make up")
cert: ctx check-env
	docker run --rm -v /var/www:/var/www -v /var/log:/var/log alpine \
		mkdir -p /var/www/certbot /var/log/letsencrypt
	-docker rm -f acme-tmp
	docker run -d --rm --name acme-tmp -p 80:80 \
		-v /var/www/certbot:/usr/share/nginx/html:ro nginx:alpine
	docker run --rm \
		-v /etc/letsencrypt:/etc/letsencrypt \
		-v /var/www/certbot:/var/www/certbot \
		certbot/certbot certonly --webroot -w /var/www/certbot \
		-d $(DOMAIN) -d www.$(DOMAIN) \
		-m $(EMAIL) --agree-tos --no-eff-email \
		|| (docker stop acme-tmp; exit 1)
	docker stop acme-tmp

# Start / rebuild the stack
up: ctx check-env
	docker compose up -d --build

down: ctx
	docker compose down

restart: ctx
	docker compose restart

# Check renewal works (staging, changes nothing)
renew-test: ctx
	docker exec certbot certbot renew --dry-run

certs: ctx
	docker exec certbot certbot certificates

logs: ctx
	docker compose logs -f