.PHONY: build test lint itest
build:
	go build ./...
test:
	go test ./...
lint:
	golangci-lint run

# Integration tests against a Postgres where deploy/bootstrap.sql has been run.
# Defaults match the throwaway container used in development.
OPENDUTY_TEST_OWNER_URL ?= postgres://openduty_owner:ownerpw@127.0.0.1:54329/openduty
OPENDUTY_TEST_APP_URL   ?= postgres://openduty_app:apppw@127.0.0.1:54329/openduty
OPENDUTY_TEST_CLAIM_URL ?= postgres://openduty_claim:claimpw@127.0.0.1:54329/openduty
itest:
	OPENDUTY_TEST_OWNER_URL=$(OPENDUTY_TEST_OWNER_URL) OPENDUTY_TEST_APP_URL=$(OPENDUTY_TEST_APP_URL) \
	OPENDUTY_TEST_CLAIM_URL=$(OPENDUTY_TEST_CLAIM_URL) go test -count=1 -p 1 ./...
