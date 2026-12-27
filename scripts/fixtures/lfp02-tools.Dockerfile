# Build from the locally verified Codex fixture image. The result is pinned by
# image ID in LFPToolImage; this file alone does not define an accepted policy.
FROM ainative-lfv2-lfp02-task:codex-0.162.1
USER root
RUN apt-get update && apt-get install -y --no-install-recommends git=1:2.39.5-0+deb12u3 && rm -rf /var/lib/apt/lists/*
LABEL ainative.lfv2.package="LFP-02" org.opencontainers.image.version="tools-git-2.39.5"
