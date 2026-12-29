# Build from the repository root:
#   docker build -f packaging/Dockerfile --build-arg VERSION=1.2.3 --build-arg REPOSITORY=owner/name -t bonito .
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -buildvcs=false \
	-ldflags "-s -w -X github.com/bonito-labs/drive/internal/cli.Version=$VERSION" \
	-o /out/bonito ./cmd/bonito && mkdir /out/data /out/licenses
RUN go run ./packaging/notices -out /out/licenses/THIRD_PARTY_NOTICES && cp LICENSE /out/licenses/ \
	&& if [ -f NOTICE ]; then cp NOTICE /out/licenses/; fi

FROM gcr.io/distroless/static-debian12:nonroot
ARG VERSION=dev
ARG REPOSITORY
LABEL org.opencontainers.image.title="Bonito Drive" \
	org.opencontainers.image.description="Self-hosted shared drive for people and AI agents" \
	org.opencontainers.image.source="${REPOSITORY:+https://github.com/$REPOSITORY}" \
	org.opencontainers.image.version="$VERSION" \
	org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/bonito /usr/local/bin/bonito
COPY --from=build /out/licenses /licenses
# A new named volume copies this owner, so the server can write to it.
COPY --from=build --chown=65532:65532 /out/data /data
ENV HOME=/data
USER 65532:65532
VOLUME ["/data"]
EXPOSE 7420
ENTRYPOINT ["/usr/local/bin/bonito"]
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s CMD ["/usr/local/bin/bonito", "health", "127.0.0.1:7420"]
CMD ["serve", "--data", "/data", "--listen", "0.0.0.0:7420", "--behind-proxy"]
