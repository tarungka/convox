.PHONY: proto test test-go test-py run-go run-py clean

PROTO_DIR := proto
GO_OUT := internal/mlpb
PY_OUT := ml

proto:
	@mkdir -p $(GO_OUT)
	protoc -I $(PROTO_DIR) \
		--go_out=$(GO_OUT) --go_opt=paths=source_relative \
		--go-grpc_out=$(GO_OUT) --go-grpc_opt=paths=source_relative \
		$(PROTO_DIR)/mlserve.proto
	cd ml && python -m grpc_tools.protoc \
		-I ../$(PROTO_DIR) --python_out=. --grpc_python_out=. \
		../$(PROTO_DIR)/mlserve.proto

test: test-go test-py

test-go:
	go test ./...

test-py:
	cd ml && pytest -q

run-go:
	go run ./cmd/livetalkd

run-py:
	cd ml && python mlserve.py

clean:
	rm -f $(GO_OUT)/*.pb.go $(PY_OUT)/*_pb2*.py
