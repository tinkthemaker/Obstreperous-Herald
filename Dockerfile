# syntax=docker/dockerfile:1

FROM node:22-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
COPY CHANGELOG.md /src/CHANGELOG.md
COPY VERSION /src/VERSION
# npm run build type-checks the tests, and one imports the shared ranking scores.
COPY internal/ranking/testdata/scores.json /src/internal/ranking/testdata/scores.json
RUN npm run build

FROM golang:1.26-alpine AS build
ARG EDITION_COMMIT=""
ENV GOTOOLCHAIN=auto
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=0 go build -tags embed -trimpath -ldflags "-s -w -X github.com/obra/edition/internal/version.Commit=${EDITION_COMMIT}" -o /out/edition ./cmd/edition

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -g 1000 -S edition \
    && adduser -u 1000 -S -G edition edition \
    && mkdir -p /data \
    && chown edition:edition /data
COPY --from=build /out/edition /usr/local/bin/edition
ENV EDITION_DB_PATH=/data/edition.db
VOLUME ["/data"]
USER edition
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/edition"]
CMD ["serve"]
