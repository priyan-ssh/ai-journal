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
