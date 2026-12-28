FROM golang:1.27-alpine AS builder
RUN apk add --no-cache git
WORKDIR /src/backend

COPY backend/go.mod backend/go.sum /src/backend/
RUN go mod download
COPY backend/ /src/backend/
COPY db/migrations/001_v4_schema.sql /src/db/migrations/001_v4_schema.sql

RUN CGO_ENABLED=0 GOOS=linux go build -o /out/mic-api ./cmd/api

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app
COPY --from=builder /out/mic-api /app/mic-api
COPY db/migrations/001_v4_schema.sql /app/migrations/001_v4_schema.sql

EXPOSE 8080
CMD ["/app/mic-api"]
