FROM debian:trixie-slim

ARG USERNAME=noob
ARG USER_UID=1000
ARG USER_GID=1000

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update && apt-get install -y --no-install-recommends \
    sudo \
    procps \
    nano \
    git \
    curl \
    unzip \
    zip \
    xz-utils \
    build-essential \
    pkg-config \
    ca-certificates \
    openssh-client \
    && rm -rf /var/lib/apt/lists/*

RUN groupadd --gid ${USER_GID} ${USERNAME} \
    && useradd \
    --uid ${USER_UID} \
    --gid ${USER_GID} \
    --create-home \
    --shell /bin/bash \
    ${USERNAME}

USER ${USERNAME}
ENV HOME=/home/${USERNAME}
ENV PATH="${HOME}/.local/bin:${PATH}"
ENV EDITOR="nano"
WORKDIR /workspaces

RUN curl -fsSL https://mise.run/bash | sh
RUN mise completion bash --install
