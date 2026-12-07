ARG BUILD_FROM=ghcr.io/home-assistant/home-assistant:2026.12.0@sha256:c9919da0a62f34530d1c640e15c4ec145e86360e22c30d6c55fb59304824f6b6
FROM --platform=linux/amd64 python:3.13.18-slim-trixie@sha256:168d3a5d10f2152f8e8d77b6843ac82c22a846cfefeef7afdf9aa630404e82a7 AS legacy_runtime

FROM --platform=${BUILDPLATFORM} golang:1.26.11-bookworm@sha256:ea47ee45f1284d60f9cc09cb2c3bb4f508c256b640bd8bb30342ff13d1adcb52 AS build_tools
ARG TARGETARCH
ENV CGO_ENABLED=0 GOOS=linux GOARCH=${TARGETARCH} GOTOOLCHAIN=local
COPY src/grant/ /src/grant/
COPY src/dewarp/ /src/dewarp/
RUN mkdir /out
WORKDIR /src/grant
RUN go build -mod=readonly -trimpath -buildvcs=false -ldflags="-s -w" -o /out/grant .
WORKDIR /src/dewarp
RUN go build -mod=readonly -trimpath -buildvcs=false -ldflags="-s -w" -o /out/g1-dewarp .

# Only ARM64 needs user-mode emulation for the vendor's x86-64 libraries.
# Debian Snapshot retains qemu-user-static 7.2+dfsg-7+deb12u18+b3 after newer updates.
RUN if [ "${TARGETARCH}" = "arm64" ]; then \
      set -eu; \
      tmp_dir="$(mktemp -d)"; \
      trap 'rm -rf "$tmp_dir"' EXIT; \
      curl --fail --silent --show-error --location --retry 3 -o "$tmp_dir/qemu.deb" \
        'https://snapshot.debian.org/file/29bb5c8126d79b55f5624b5a09d8b5427ea3469d'; \
      printf '%s  %s\n' 'e420c417c12b42ca774795b62888d5388da0e08c1ef263dea1490e5ce4e32a0b' "$tmp_dir/qemu.deb" | sha256sum -c -; \
      dpkg-deb --fsys-tarfile "$tmp_dir/qemu.deb" | tar -xf - -C "$tmp_dir" ./usr/bin/qemu-x86_64-static; \
      install -m 0555 "$tmp_dir/usr/bin/qemu-x86_64-static" /out/qemu-x86_64; \
    fi

FROM ${BUILD_FROM}
WORKDIR /opt/g1
COPY --from=legacy_runtime / /opt/g1/amd64/
COPY --from=build_tools /out/ /opt/g1/
COPY --chmod=0555 dewarp.sh /opt/g1/
COPY --chmod=0444 service.py check_transport.py native_media.py audio_frames.py rtsp.yaml cylindrical.json /opt/g1/
ENTRYPOINT ["python3", "-I", "-B", "/opt/g1/service.py"]
