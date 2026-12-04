# syntax=docker/dockerfile:1
FROM node:22-bookworm-slim@sha256:e9f565d32859f0cbfb52125eafe8be39390f24dac302dc3cdf566e8ba3ab21ee AS node
FROM wordpress@sha256:9b46af6a41fd0dcb2e5cf85033a6350d05010356847ede1cfcac5cf94292eb26
COPY --from=node /usr/local/bin/node /usr/local/bin/
COPY --from=node /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/npm
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/playwright HOME=/tmp
WORKDIR /opt/artexseo-preview
COPY deploy/preview/package*.json ./
RUN ln -s ../lib/node_modules/npm/bin/npm-cli.js /usr/local/bin/npm \
    && npm ci --omit=dev --ignore-scripts \
    && node node_modules/playwright/cli.js install --with-deps chromium \
    && rm -rf /var/lib/apt/lists/*
COPY deploy/preview/browser.cjs ./
COPY integrations/wordpress/theme-artifact-check.php ./
ARG ARTEX_VERSION=dev
ARG ARTEX_REVISION
LABEL org.opencontainers.image.source="https://github.com/antoinettebrya/ARTEXSEO" \
      org.opencontainers.image.version="${ARTEX_VERSION}" \
      org.opencontainers.image.revision="${ARTEX_REVISION}"
USER 1000:1000
ENTRYPOINT ["/usr/bin/flock","--nonblock","--conflict-exit-code","73","--no-fork","/run/artexseo-preview","node","/opt/artexseo-preview/browser.cjs"]
