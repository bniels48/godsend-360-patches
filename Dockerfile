# GODsend 360 headless server, see docs/headless-setup.md#docker
# Stage 1 builds the web console, stage 2 embeds it into the Go binary.
FROM node:22-alpine AS web
WORKDIR /build
COPY web/package.json web/package-lock.json web/
RUN npm --prefix web ci
COPY web/ web/
# vite writes to ../src/server/interfaces/http/webui (relative to web/)
RUN mkdir -p src/server/interfaces/http && npm --prefix web run build

FROM golang:1.24-alpine AS build
WORKDIR /build
COPY src/server/go.mod src/server/go.sum ./
RUN go mod download
COPY src/server/ .
COPY --from=web /build/src/server/interfaces/http/webui ./interfaces/http/webui
RUN CGO_ENABLED=0 go build -o /godsend .

FROM alpine:3.21
RUN apk add --no-cache ca-certificates aria2
RUN adduser -D -u 1000 godsend && mkdir -p /data && chown godsend:godsend /data
COPY --from=build /godsend /usr/local/bin/godsend
ENV GODSEND_HOME=/data
EXPOSE 8080
USER godsend
ENTRYPOINT ["godsend"]
