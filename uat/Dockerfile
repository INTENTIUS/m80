FROM python:3.12-slim
ARG TARGETARCH
RUN apt-get update -qq && apt-get install -qq -y curl ca-certificates jq unzip less groff >/dev/null && rm -rf /var/lib/apt/lists/*
RUN curl -fsSL -o /usr/local/bin/kubectl \
      "https://dl.k8s.io/release/v1.31.0/bin/linux/${TARGETARCH}/kubectl" && chmod +x /usr/local/bin/kubectl
RUN case "${TARGETARCH}" in amd64) A=x86_64 ;; arm64) A=aarch64 ;; esac; \
    curl -fsSL -o /tmp/awscli.zip "https://awscli.amazonaws.com/awscli-exe-linux-${A}.zip" \
    && unzip -q /tmp/awscli.zip -d /tmp && /tmp/aws/install >/dev/null && rm -rf /tmp/awscli.zip /tmp/aws
RUN pip install --no-cache-dir robotframework>=7.0 >/dev/null
# The microvm CLI. A binary at uat/microvm-linux-<arch> wins: a release gate
# runs before its release is published, so the download can be stale or
# missing at that moment. Otherwise it is downloaded, from the release named
# by MICROVM_CLI_VERSION (a tag such as v1.0.19) or from the latest one.
#
# The Dockerfile is a source of the COPY only so that it always has one, with
# or without a binary present.
ARG MICROVM_CLI_VERSION=latest
COPY Dockerfile microvm-linux-* /tmp/cli/
RUN if [ -f "/tmp/cli/microvm-linux-${TARGETARCH}" ]; then \
      echo "microvm CLI: from the build context"; \
      install -m 0755 "/tmp/cli/microvm-linux-${TARGETARCH}" /usr/local/bin/microvm; \
    else \
      case "${MICROVM_CLI_VERSION}" in \
        latest) url="https://github.com/codriverlabs/KubeMicroVM/releases/latest/download/microvm-linux-${TARGETARCH}" ;; \
        *) url="https://github.com/codriverlabs/KubeMicroVM/releases/download/${MICROVM_CLI_VERSION}/microvm-linux-${TARGETARCH}" ;; \
      esac; \
      echo "microvm CLI: ${url}"; \
      curl -fsSL -o /usr/local/bin/microvm "${url}" && chmod +x /usr/local/bin/microvm; \
    fi \
    && rm -rf /tmp/cli
WORKDIR /uat
ENTRYPOINT ["robot"]
