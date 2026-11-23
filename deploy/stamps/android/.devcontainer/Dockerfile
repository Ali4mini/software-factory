# Android devcontainer sandbox for {{.ProjectName}}
# Baked OpenJDK 17 + Android SDK cmdline-tools with isolated Gradle cache and zero secrets.
FROM eclipse-temurin:17-jdk-jammy

ARG DEBIAN_FRONTEND=noninteractive
ARG ANDROID_CMDLINE_TOOLS_VERSION=11076708
ARG ANDROID_COMPILE_SDK=34
ARG ANDROID_BUILD_TOOLS=34.0.0

RUN apt-get update && apt-get install -y --no-install-recommends \
    bash \
    ca-certificates \
    curl \
    git \
    gnupg \
    openssh-client \
    unzip \
    xz-utils \
  && rm -rf /var/lib/apt/lists/*

ENV ANDROID_HOME=/opt/android-sdk \
    ANDROID_SDK_ROOT=/opt/android-sdk \
    GRADLE_USER_HOME=/cache/gradle
ENV PATH="${ANDROID_HOME}/cmdline-tools/latest/bin:${ANDROID_HOME}/platform-tools:${PATH}"

RUN mkdir -p "${ANDROID_HOME}/cmdline-tools" \
  && curl -fsSL "https://dl.google.com/android/repository/commandlinetools-linux-${ANDROID_CMDLINE_TOOLS_VERSION}_latest.zip" -o /tmp/cmdline-tools.zip \
  && unzip -q /tmp/cmdline-tools.zip -d /tmp/cmdline-tools \
  && mv /tmp/cmdline-tools/cmdline-tools "${ANDROID_HOME}/cmdline-tools/latest" \
  && rm -rf /tmp/cmdline-tools /tmp/cmdline-tools.zip \
  && yes | sdkmanager --licenses >/dev/null \
  && sdkmanager --install \
    "platform-tools" \
    "platforms;android-${ANDROID_COMPILE_SDK}" \
    "build-tools;${ANDROID_BUILD_TOOLS}"

RUN groupadd --gid 1000 dev \
  && useradd --uid 1000 --gid 1000 -m -s /bin/bash dev \
  && mkdir -p /workspace /cache/gradle \
  && chown -R dev:dev /workspace /cache/gradle "${ANDROID_HOME}"

USER dev
# Optional: install the official Antigravity CLI (`agy`) when using `harness: antigravity`:
# RUN curl -fsSL https://antigravity.google/cli/install.sh | bash
# ENV PATH="/home/dev/.local/bin:${PATH}"
# Optional: install the Cursor CLI (`agent`) when using `harness: cursor`:
# RUN curl https://cursor.com/install -fsS | bash
# ENV PATH="/home/dev/.local/bin:${PATH}"
WORKDIR /workspace
