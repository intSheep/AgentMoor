# Build context contains cmd/, internal/, go.mod, go.sum,
# tests/kubernetes/install_native.py, install_assets.py and public ca.crt.
ARG GO_IMAGE
ARG RUNTIME_IMAGE
FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=1 go build -trimpath -o /agentmoor ./cmd/agentmoor

FROM ${RUNTIME_IMAGE}
COPY tests/kubernetes/install_native.py tests/kubernetes/install_assets.py /opt/build/
# Downloads only the repository's checksum-pinned official Codex package.
RUN python3 /opt/build/install_native.py codex --progress && rm /opt/build/install_native.py /opt/build/install_assets.py
COPY --from=build /agentmoor /usr/local/bin/agentmoor
COPY ca.crt /usr/local/share/ca-certificates/agentmoor.crt
COPY ca.crt /etc/agentmoor/gateway-ca.pem
RUN chmod 0444 /usr/local/share/ca-certificates/agentmoor.crt /etc/agentmoor/gateway-ca.pem && update-ca-certificates
USER 65532:65532
CMD ["agentmoor", "--help"]
