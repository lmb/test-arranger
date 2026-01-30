FROM docker.io/library/golang:latest AS builder

WORKDIR /build
COPY . ./
RUN CGO_ENABLED=0 go build -o test-arranger .

FROM scratch
COPY --from=builder /build/test-arranger /test-arranger
ENTRYPOINT ["/test-arranger"]
