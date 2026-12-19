.PHONY: build image test lint clean

build:
	mkdir -p bin
	go build -trimpath -o bin/rivergate-anubis-csi-provider ./cmd/rivergate-anubis-csi-provider

image:
	docker buildx build --load --build-context rivergate-sdk-go=../rivergate-sdk-go -t rivergate-anubis-csi-provider:dev .

test:
	go test ./...

lint:
	go vet ./...

clean:
	rm -rf bin
