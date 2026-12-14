.PHONY: lint fmt vuln sec

lint:
	go tool golangci-lint run ./...

fmt:
	go tool golangci-lint fmt ./...

vuln:
	go tool govulncheck ./...

sec:
	go run github.com/securego/gosec/v2/cmd/gosec@v2.30.0 \
		-exclude-dir=.superpowers -nosec-require-rules -nosec-require-justification ./...
