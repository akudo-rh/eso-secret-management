# Build: OpenShift BuildConfig (Docker strategy, binary source) or podman build.
# go.mod requires Go >= 1.24.5. If the go-toolset image is older, the Go
# command downloads a newer toolchain (GOTOOLCHAIN=auto), which needs access
# to proxy.golang.org.
FROM registry.access.redhat.com/ubi9/go-toolset:latest AS build
WORKDIR /opt/app-root/src
COPY --chown=1001:0 go.mod go.sum ./
RUN go mod download
COPY --chown=1001:0 *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /tmp/oci-wi-broker .

FROM registry.access.redhat.com/ubi9/ubi-minimal:latest
COPY --from=build /tmp/oci-wi-broker /usr/local/bin/oci-wi-broker
USER 1001
EXPOSE 8443
ENTRYPOINT ["/usr/local/bin/oci-wi-broker"]
