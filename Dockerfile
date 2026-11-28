FROM golang:alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 GOOS=linux go build -o /app/manager ./cmd/repository-manager/

FROM alpine:latest
RUN adduser -D -u 1000 appuser
COPY --from=builder /app/manager /app/manager
COPY web/ /web/
COPY migrations/ /migrations/
USER appuser
EXPOSE 8081
CMD ["/app/manager"]
