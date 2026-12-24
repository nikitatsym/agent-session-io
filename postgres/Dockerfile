ARG PGVECTOR_COMMIT=f37c13f68b57d2c3472b2214fbcff699d6d34876
ARG PG_TEXTSEARCH_COMMIT=fa142d049d08eac45a263f5abc250c8877ae076e

FROM postgres:18.7-trixie@sha256:5bf055c7e002b432aea71501b03b09c53097f68e4456a87529efb48637fae579 AS builder

ARG PGVECTOR_COMMIT
ARG PG_TEXTSEARCH_COMMIT

# Built with a later minor release's headers, an extension may need a symbol this server lacks and keep it from starting.
RUN apt-get update \
	&& apt-get install -y --no-install-recommends \
		build-essential \
		ca-certificates \
		git \
		"postgresql-server-dev-18=${PG_VERSION}" \
	&& rm -rf /var/lib/apt/lists/*

WORKDIR /build

# OPTFLAGS="" drops -march=native so the artifact matches the build platform, not the build host CPU.
RUN git clone https://github.com/pgvector/pgvector.git pgvector \
	&& cd pgvector \
	&& git checkout --detach "${PGVECTOR_COMMIT}" \
	&& test "$(git rev-parse HEAD)" = "${PGVECTOR_COMMIT}" \
	&& make OPTFLAGS="" \
	&& make install

RUN git clone https://github.com/timescale/pg_textsearch.git pg_textsearch \
	&& cd pg_textsearch \
	&& git checkout --detach "${PG_TEXTSEARCH_COMMIT}" \
	&& test "$(git rev-parse HEAD)" = "${PG_TEXTSEARCH_COMMIT}" \
	&& make \
	&& make install

FROM postgres:18.7-trixie@sha256:5bf055c7e002b432aea71501b03b09c53097f68e4456a87529efb48637fae579

COPY --from=builder /usr/lib/postgresql/18/lib/vector.so /usr/lib/postgresql/18/lib/
COPY --from=builder /usr/lib/postgresql/18/lib/pg_textsearch.so /usr/lib/postgresql/18/lib/
COPY --from=builder /usr/share/postgresql/18/extension/vector.control /usr/share/postgresql/18/extension/
COPY --from=builder /usr/share/postgresql/18/extension/vector--*.sql /usr/share/postgresql/18/extension/
COPY --from=builder /usr/share/postgresql/18/extension/pg_textsearch.control /usr/share/postgresql/18/extension/
COPY --from=builder /usr/share/postgresql/18/extension/pg_textsearch--*.sql /usr/share/postgresql/18/extension/
COPY --from=builder /build/pgvector/LICENSE /usr/share/doc/pgvector/LICENSE
COPY --from=builder /build/pg_textsearch/LICENSE /usr/share/doc/pg_textsearch/LICENSE
COPY --from=builder /build/pg_textsearch/NOTICE /usr/share/doc/pg_textsearch/NOTICE
