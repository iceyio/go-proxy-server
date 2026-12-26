FROM golang:alpine AS builder
ENV GOTOOLCHAIN=auto
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/proxy ./cmd/proxy && \
    CGO_ENABLED=0 go build -trimpath -o /out/backend ./demo/backend

FROM alpine:3.21
RUN apk add --no-cache ca-certificates
COPY --from=builder /out/proxy /usr/local/bin/proxy
COPY --from=builder /out/backend /usr/local/bin/backend

EXPOSE 8080 9090
ENTRYPOINT ["/usr/local/bin/proxy"]
CMD ["-config", "/etc/proxy/config.yaml"]
