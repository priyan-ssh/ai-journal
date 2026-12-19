# syntax=docker/dockerfile:1

# Toolchain: Go plus a pinned SQLCipher, built as a static libsqlite3.
FROM docker.io/library/golang:1.27-bookworm AS toolchain

ARG SQLCIPHER_VERSION=4.22.0
ARG SQLCIPHER_SHA256=da37fa00352b7f95fbea49edbe564bceb6279ba780fe011caf6c3bf4d9807089

RUN apt-get update \
 && apt-get install -y --no-install-recommends libssl-dev \
 && rm -rf /var/lib/apt/lists/*

RUN set -eux; \
    mkdir -p /tmp/src /opt/sqlcipher/include /opt/sqlcipher/lib; \
    curl -fsSL "https://github.com/sqlcipher/sqlcipher/archive/refs/tags/v${SQLCIPHER_VERSION}.tar.gz" -o /tmp/src.tgz; \
    echo "${SQLCIPHER_SHA256}  /tmp/src.tgz" | sha256sum -c -; \
    tar xzf /tmp/src.tgz -C /tmp/src --strip-components=1; \
    cd /tmp/src; \
    ./configure --with-tempstore=always --disable-tcl; \
    make sqlite3.c; \
    gcc -O2 -fPIC -c sqlite3.c -o sqlite3.o \
      -DSQLITE_HAS_CODEC \
      -DSQLITE_EXTRA_INIT=sqlcipher_extra_init \
      -DSQLITE_EXTRA_SHUTDOWN=sqlcipher_extra_shutdown \
      -DSQLITE_TEMP_STORE=3 \
      -DSQLITE_THREADSAFE=1 \
      -DSQLITE_ENABLE_FTS5 \
      -DSQLITE_OMIT_LOAD_EXTENSION \
      -DHAVE_USLEEP=1; \
    ar rcs /opt/sqlcipher/lib/libsqlite3.a sqlite3.o; \
    cp sqlite3.h src/sqlite3ext.h /opt/sqlcipher/include/; \
    cp LICENSE.txt /opt/sqlcipher/LICENSE; \
    rm -rf /tmp/src /tmp/src.tgz

ENV CGO_ENABLED=1 \
    CGO_CFLAGS="-O2 -I/opt/sqlcipher/include" \
    CGO_LDFLAGS="-L/opt/sqlcipher/lib" \
    GOFLAGS="-tags=libsqlite3,sqlite_omit_load_extension"

WORKDIR /src

# UI: Vite builds the React app into /web/dist/app.
FROM docker.io/library/node:22-bookworm-slim AS ui
ENV COREPACK_ENABLE_DOWNLOAD_PROMPT=0
RUN corepack enable
WORKDIR /web
COPY web/package.json web/pnpm-lock.yaml ./
RUN --mount=type=cache,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile
COPY web/ ./
RUN pnpm build

# Server: the toolchain plus the sources and the built UI.
FROM toolchain AS build
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY web/embed.go web/embed.go
COPY web/dist/placeholder web/dist/placeholder
COPY --from=ui /web/dist/app web/dist/app
RUN go build -trimpath -buildvcs=false -ldflags="-s -w" -o /out/ai-journal ./cmd/ai-journal

# Runtime: the same Debian release as the builder, so glibc and libcrypto match.
FROM docker.io/library/debian:bookworm-slim AS runtime
RUN apt-get update \
 && apt-get install -y --no-install-recommends libssl3 \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/ai-journal /usr/local/bin/ai-journal
# SQLCipher is linked into the binary; its licence must travel with it.
COPY --from=toolchain /opt/sqlcipher/LICENSE /usr/share/doc/ai-journal/licenses/SQLCIPHER-LICENSE
ENV DATA_DIR=/data
USER 65532:65532
ENTRYPOINT ["ai-journal"]
CMD ["serve"]
