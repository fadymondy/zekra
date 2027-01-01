# Zekra API image (build context: the repo root). Serves the API, MCP and gRPC; the console
# is the Next app in web/ and ships as its own image (web/Dockerfile).
#
# Hosbah's fast deploy track always builds <checkout>/Dockerfile, so this file must stay a
# working API build — keep it identical to deploy/hosbah/api.Dockerfile. The generated
# sqlc/gqlgen code is not committed, so it is generated here. The schema is still migrated
# by hand before a binary that needs it ships (DEPLOY.md, "schema before binary").
FROM golang:1.27 AS api
COPY --from=sqlc/sqlc:1.31.1 /workspace/sqlc /usr/local/bin/sqlc
WORKDIR /src
# go.sum lacks gqlgen's own tool deps (the production Dockerfile.api builds the same way).
ENV GOFLAGS=-mod=mod
# go.mod replaces the togo plugins with ./plugins/*, so the whole tree is needed before download.
COPY . .
RUN go mod download
RUN sqlc generate && go run github.com/99designs/gqlgen generate
RUN CGO_ENABLED=0 go build -o /out/zekra ./cmd/api

FROM gcr.io/distroless/static-debian12
WORKDIR /app
COPY --from=api /out/zekra /app/zekra
COPY lang/ /app/lang/
ENV ADDR=:8080
EXPOSE 8080 50051
# /api/health is 503 while the database schema is behind this binary (DEPLOY.md), so the container
# reads "unhealthy" instead of looking fine.
HEALTHCHECK --interval=30s --timeout=6s --start-period=90s --retries=3 CMD ["/app/zekra", "healthcheck"]
ENTRYPOINT ["/app/zekra"]
