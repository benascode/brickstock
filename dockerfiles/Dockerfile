# brickstock: a static binary on distroless, running as non-root. The build
# context is the root of the repository.
FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS build
WORKDIR /src
COPY go/go.mod go/go.sum ./
RUN go mod download
COPY go/cmd cmd
COPY go/internal internal
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/brickstock ./cmd/brickstock \
    && mkdir /out/data

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/brickstock /brickstock
# For the automatic update: the files that belong to this version. Not .env.
COPY docker-compose/compose*.yml docker-compose/Caddyfile docker-compose/database.sql /docker-compose/
COPY docker-compose/systemd /docker-compose/systemd
# A new volume takes over the owner of this folder.
COPY --from=build --chown=65532:65532 /out/data /data
ENV BRICKSTOCK_DATA=/data BRICKSTOCK_ADDR=:8080
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/brickstock"]
CMD ["web"]
