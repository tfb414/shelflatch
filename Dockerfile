# NOT TESTED: this file has never been built.
FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH TARGETVARIANT VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/shelflatch ./cmd/shelflatch \
 && mkdir -p /out/srv /out/database /out/config

FROM scratch
COPY --from=build /out/shelflatch /shelflatch
COPY LICENSE NOTICE.md /
COPY --from=build --chown=1000:1000 /out/srv /srv
COPY --from=build --chown=1000:1000 /out/database /database
COPY --from=build --chown=1000:1000 /out/config /config
# Port 80, every address and /srv, as in the original image. Shelflatch refuses
# to start if its own data would be lost with the container.
ENV SHELFLATCH_IMAGE=1
USER 1000:1000
EXPOSE 80
HEALTHCHECK --start-period=5s --interval=30s --timeout=3s CMD ["/shelflatch", "healthcheck"]
ENTRYPOINT ["/shelflatch"]
