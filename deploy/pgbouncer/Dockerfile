# Builds PgBouncer as one file without dependencies, so that it runs on any
# Linux host. Fixes in OpenSSL and libevent need a new build.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e AS build
RUN apk add --no-cache build-base pkgconf libevent-dev libevent-static openssl-dev openssl-libs-static
ADD --checksum=sha256:bc3c7241160cda1648d34a89bea317b2a0be5db0a276b4232b4a880d603956d7 \
    https://www.pgbouncer.org/downloads/files/1.26.2/pgbouncer-1.26.2.tar.gz /src.tar.gz
RUN mkdir /src && tar -xzf /src.tar.gz -C /src --strip-components=1
WORKDIR /src
RUN ./configure --without-cares --without-pam --without-systemd --without-ldap LDFLAGS="-static" PKG_CONFIG="pkg-config --static" \
    && make -j4 pgbouncer && strip pgbouncer

FROM scratch
COPY --from=build /src/pgbouncer /pgbouncer
