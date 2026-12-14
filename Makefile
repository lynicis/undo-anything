.PHONY: lint fmt vuln sec

lint:
	go tool golangci-lint run ./...

fmt:
	go tool golangci-lint fmt ./...

vuln:
	go tool govulncheck ./...

sec:
	go tool gosec \
	-exclude-dir=.superpowers \
	-nosec-require-rules \
	-nosec-require-justification \
	./...
