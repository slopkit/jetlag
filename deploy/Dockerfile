# Build from the repository root:  docker build -f deploy/Dockerfile -t jetlag .
# Needs network (it downloads epochd and applies patches/epochd/*.patch).
FROM golang:1.27 AS build
RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY . .
RUN bash scripts/epochd.sh \
 && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o /out/jetlag ./cmd/jetlag

# CA certificates are needed to talk to the API server; the service account
# supplies the cluster CA, but a plain distroless static image is enough.
FROM gcr.io/distroless/static-debian12
COPY --from=build /out/jetlag /jetlag
ENTRYPOINT ["/jetlag"]
# For platforms that cannot pass arguments (SlopKit Push): the gateway is
# selected with JETLAG_GATEWAY=1 and configured with POD_NAMESPACE and
# JETLAG_TOKEN. The DaemonSet passes its own arguments.
CMD ["serve", "--listen=0.0.0.0:7420"]
