# Build from the repository root:  docker build -f deploy/Dockerfile -t jetlag .
# Needs network: scripts/epochd.sh clones the slopkit/epochd fork, an internal
# GitLab project. Pass a token that can read it as a build secret, for example
# in CI:
#   --secret id=epochd_token,env=CI_JOB_TOKEN --build-arg EPOCHD_USER=gitlab-ci-token
# A token in a URL would show in `ps` and stay in the image history.
# EPOCHD_URL points at another repository.
FROM golang:1.27 AS build
ARG EPOCHD_URL
ARG EPOCHD_USER=oauth2
RUN apt-get update && apt-get install -y --no-install-recommends git jq ca-certificates && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY . .
RUN --mount=type=secret,id=epochd_token \
    git config --global credential.https://gitlab.techtailors.net.helper \
      '!f() { test "$1" = get && test -r /run/secrets/epochd_token || exit 0; echo "username=$EPOCHD_USER"; echo "password=$(cat /run/secrets/epochd_token)"; }; f' \
 && bash scripts/epochd.sh \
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
