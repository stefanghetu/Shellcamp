.PHONY: proto build daemon api test test-native tools db-up db-down migrate-up migrate-down migrate-new db-psql seed labs demo

# Needs buf, protoc-gen-go and protoc-gen-go-grpc on PATH (make tools).
proto:
	buf lint
	buf generate

build:
	go build -buildvcs=false -o bin/ ./cmd/... # the same code gives the same files, see deploy/install.sh

daemon: build
	bin/shellcampd -driver docker -socket $(XDG_RUNTIME_DIR)/shellcamp/shellcampd.sock

api: build
	bin/api -dev-user admin -image alpine -db "$(DB_URL)" -daemon-socket $(XDG_RUNTIME_DIR)/shellcamp/shellcampd.sock

# The database tests need make db-up first; each makes its own database and drops it.
test:
	go vet ./...
	TEST_DB_URL="$(DB_URL)" go test ./...

test-native:
	scripts/test-native.sh

tools:
	go install github.com/bufbuild/buf/cmd/buf@v1.75.0
	go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
	go install -tags postgres github.com/golang-migrate/migrate/v4/cmd/migrate@v4.18.1

DB_URL ?= postgres://shellcamp:shellcamp@localhost:5432/shellcamp?sslmode=disable

db-up:
	docker compose up -d db

db-down:
	docker compose down

migrate-up:
	migrate -path migrations -database "$(DB_URL)" up

migrate-down:
	migrate -path migrations -database "$(DB_URL)" down 1

migrate-new:
	migrate create -ext sql -dir migrations -seq $(name)

db-psql:
	docker exec -it shellcamp-db psql -U shellcamp -d shellcamp

seed:
	docker exec -i shellcamp-db psql -U shellcamp -d shellcamp -v ON_ERROR_STOP=1 < seed/seed.sql

# The runtime labs, after make seed.
labs:
	docker exec -i shellcamp-db psql -U shellcamp -d shellcamp -v ON_ERROR_STOP=1 < labs/runtime.sql

# Made-up data, everybody's password is shellcamp1, admin's too.
demo: seed labs
	docker exec -i shellcamp-db psql -U shellcamp -d shellcamp -v ON_ERROR_STOP=1 < seed/demo.sql
