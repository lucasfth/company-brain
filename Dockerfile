# syntax=docker/dockerfile:1
FROM golang:1.27 AS gomod
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

# Build the SPA; its output (internal/webapi/dist) is embedded by the Go
# binary via go:embed.
FROM node:22-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM golang:1.27 AS build
WORKDIR /src
COPY --from=gomod /src/go.mod /src/go.sum ./
COPY . .
COPY --from=web /src/internal/webapi/dist ./internal/webapi/dist
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/lucasfth/company-brain/internal/server.Version=${VERSION}" -o /company-brain ./cmd/company-brain

FROM gcr.io/distroless/static-debian12:nonroot
LABEL io.modelcontextprotocol.server.name="io.github.lucasfth/company-brain"
COPY --from=build /company-brain /company-brain
EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/company-brain"]
CMD ["serve", "-addr", ":8080"]
