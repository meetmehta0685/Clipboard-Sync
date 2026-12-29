# The relay server with the phone app.
FROM node:24-alpine AS web
WORKDIR /src
RUN npm install --global pnpm@11
COPY web/package.json web/pnpm-lock.yaml ./
RUN pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

FROM golang:1.27-alpine AS relay
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/relay cmd/relay
COPY internal internal
RUN CGO_ENABLED=0 go build -o /relay ./cmd/relay

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=relay /relay /relay
COPY --from=web /src/dist /web
EXPOSE 8787
ENTRYPOINT ["/relay", "-web", "/web"]
