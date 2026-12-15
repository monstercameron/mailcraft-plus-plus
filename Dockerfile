FROM rust:1.99-bookworm AS tools
WORKDIR /src
RUN rustup target add wasm32-unknown-unknown
RUN set -eux; arch="$(uname -m)"; case "$arch" in \
      aarch64) trunk=b1d8e60e454f7fc182d9a4d95d1506ffbae947d8ba90f8f6f02da93b60f980f9; bindgen=2ed4351c35dd9440308bbb02767d47ea278efe851a52465300f3c94f5b6c2a87 ;; \
      x86_64) trunk=f2b4680cd239693a646a2795e4633c625328d7b2a044fbe749fa3a2fe9e7036b; bindgen=82d12bb940e2d4e72e0d5605387fc1b8ca179044e012b620f0ce4e7440e8320e ;; \
      *) exit 1 ;; esac; \
    curl -fsSL --retry 3 "https://github.com/trunk-rs/trunk/releases/download/v0.21.14/trunk-$arch-unknown-linux-gnu.tar.gz" -o /tmp/trunk.tgz; \
    curl -fsSL --retry 3 "https://github.com/wasm-bindgen/wasm-bindgen/releases/download/0.2.129/wasm-bindgen-0.2.129-$arch-unknown-linux-musl.tar.gz" -o /tmp/wbg.tgz; \
    echo "$trunk  /tmp/trunk.tgz" | sha256sum -c -; echo "$bindgen  /tmp/wbg.tgz" | sha256sum -c -; \
    tar -xzf /tmp/trunk.tgz -C /usr/local/bin trunk; \
    tar -xzf /tmp/wbg.tgz -C /usr/local/bin --strip-components=1 "wasm-bindgen-0.2.129-$arch-unknown-linux-musl/wasm-bindgen"; \
    trunk --version; wasm-bindgen --version

FROM tools AS web
ENV CARGO_BUILD_JOBS=6 RAYON_NUM_THREADS=2 CARGO_PROFILE_RELEASE_LTO=false CARGO_PROFILE_RELEASE_OPT_LEVEL=s MAILCRAFT_REPORT_URL=""
COPY Cargo.toml Cargo.lock NOTICE LICENSE-MIT VERSION ./
COPY crates crates
COPY assets assets
COPY contributors contributors
COPY xtask xtask
COPY apps/mailcraft apps/mailcraft
COPY apps/mailcraft-cli apps/mailcraft-cli
COPY apps/mailcraft-personal/Cargo.toml apps/mailcraft-personal/
COPY apps/mailcraft-personal/src/lib.rs apps/mailcraft-personal/src/
COPY apps/mailcraft-web/Cargo.toml apps/mailcraft-web/
# Build the dependency graph independently of browser and server edits.
RUN mkdir -p apps/mailcraft-web/src && printf 'fn main() {}\n' > apps/mailcraft-web/src/main.rs && \
    cargo build --locked --target wasm32-unknown-unknown --release -p mailcraft-web
COPY apps/mailcraft-web apps/mailcraft-web
RUN rustc --edition=2024 -C opt-level=s -C target-feature=+crt-static -C strip=symbols apps/mailcraft-web/src/importance_reader.rs -o /importance-reader
RUN touch apps/mailcraft-web/src/main.rs && cd apps/mailcraft-web && trunk build --release --locked
RUN cargo run --locked --release -p xtask -- web-externalise dist/web && cp LICENSE-MIT dist/web/LICENSE-MIT.txt && cp NOTICE dist/web/NOTICE.txt

RUN cp assets/dictionaries/en_US/README_en_US.txt dist/web/LICENSE-en_US-dictionary.txt && \
    gzip -6 -nk dist/web/*.wasm dist/web/*.js

FROM golang:1.27-bookworm AS server
WORKDIR /src
COPY relay/go.* ./
RUN go mod download
COPY relay/*.go ./
COPY --from=web /importance-reader /importance-reader
RUN CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /relay .

RUN mkdir /data && chown 65532:65532 /data && chmod 700 /data
FROM scratch
COPY --from=server --chown=65532:65532 /data /data
COPY --from=server /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=server /relay /relay
COPY --from=web /importance-reader /importance-reader
COPY --from=web /src/dist/web /site
USER 65532:65532
ENV MAIL_ORIGIN=http://127.0.0.1:8772
EXPOSE 8772
ENTRYPOINT ["/relay","-root","/site","-container","-db","/data/inbox.sqlite"]
CMD ["-listen","0.0.0.0:8772"]
