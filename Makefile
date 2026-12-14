PHONY: lint fmt vuln

lint:
	go tool golangci-lint run ./...

fmt:
	go tool golangci-lint fmt ./...

vuln:
	go tool govulncheck ./...
