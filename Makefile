.PHONY: proto test tools

# Needs buf, protoc-gen-go and protoc-gen-go-grpc on PATH (make tools).
proto:
	buf lint
	buf generate

test:
	go vet ./...
	go test ./...

tools:
	go install github.com/bufbuild/buf/cmd/buf@v1.75.0
	go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2
