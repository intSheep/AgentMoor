# Build context contains cmd/, internal/, go.mod, go.sum,
# tests/kubernetes/install_native.py and the public ca.crt. No private files.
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
COPY tests/kubernetes/install_native.py /opt/build/install_native.py
# Downloads only the repository's checksum-pinned official Codex package.
RUN python3 /opt/build/install_native.py codex && rm /opt/build/install_native.py
COPY --from=build /agentmoor /usr/local/bin/agentmoor
COPY --chmod=0444 ca.crt /usr/local/share/ca-certificates/agentmoor.crt
COPY --chmod=0444 ca.crt /etc/agentmoor/gateway-ca.pem
RUN update-ca-certificates
USER 65532:65532
CMD ["agentmoor", "--help"]
