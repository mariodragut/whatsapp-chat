FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

# distroless has no shell or health tool, so no HEALTHCHECK here.
FROM gcr.io/distroless/static:nonroot
WORKDIR /app
COPY --from=build /out/server /app/server
ENV PORT=8080 \
    DB_PATH=data/demo.db \
    USERS_FILE=users.yaml \
    STOCK_FILE=stock.yaml
EXPOSE 8080
USER 65532:65532
ENTRYPOINT ["/app/server"]
