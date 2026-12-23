# syntax=docker/dockerfile:1
# MusicOps Linux amd64 container: Go core only, no Python runtime.
#
# Build stage: Go toolchain plus the Python *build tools* that
# packaging/prepare_engines.py needs (a venv + PyInstaller to freeze
# FlareSolverr). That Python is a build-time tool only: nothing from it
# is copied into the runtime stage, and the runtime image contains no
# Python interpreter and no .py files.
#
# The one exception is the FlareSolverr engine itself: it is a
# third-party PyInstaller-frozen binary produced by prepare_engines.py
# and shipped under /opt/musicops/tools/services/flaresolverr/. It is not
# MusicOps code. The no-Python scan (native/core/internal/smoke.
# CheckNoPython) excludes the services directory for exactly this
# reason, and the engines check verifies the frozen binaries separately.

ARG VERSION=0.0.0-dev
ARG REVISION=unknown
ARG WRAPPER_V2_COMMIT=c87379dc611e48d92d7dbd55d70ec337b0b12dab

FROM golang:1.26.3-bookworm AS build
ARG VERSION
ENV DEBIAN_FRONTEND=noninteractive
# git clones the pinned engine sources; python3-venv builds the
# FlareSolverr freeze; libpython3.11 is the Python shared library
# PyInstaller needs to freeze it (bookworm's python3 package does not
# ship it; without it the build fails with "Python shared library
# ('libpython3.11.so.1.0') was not found", release run 42599831641);
# chromium/chromedriver are what prepare_engines.py links into the
# Linux engine output (a symlink to /usr/bin/chromium and a copy of
# /usr/bin/chromedriver). No gcc: every Go build below sets
# CGO_ENABLED=0, including the go-music-dl build inside
# prepare_engines.py.
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates chromium chromium-driver git libpython3.11 python3 python3-venv \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /build
# Go module cache first, so dependency downloads are cached across
# source edits; then the full core source.
COPY native/core/go.mod native/core/go.sum ./native/core/
RUN cd native/core && go mod download
COPY native/core ./native/core
COPY packaging ./packaging
# collect_licenses.py (run by prepare_engines.py) copies the PlaylistOut
# license out of docs/references when present.
COPY docs/references ./docs/references
# Managed engines: go-music-dl + FlareSolverr (+ engines.json and
# licenses). Needs network: engine sources are cloned from GitHub at
# pinned revisions, and the FlareSolverr requirements are pip-installed
# into a throwaway venv. Output layout is <output>/go-music-dl,
# <output>/flaresolverr, <output>/licenses, <output>/engines.json.
RUN python3 packaging/prepare_engines.py --output /engines --cache /engine-build
# Go core + release gate + container smoke tool. The core and
# docker-smoke link internal/version, so they get the -X injection;
# releasegate does not, and -X on a symbol that is not in the binary
# fails the build, so releasegate is built without it.
WORKDIR /build/native/core
RUN CGO_ENABLED=0 go build -trimpath \
      -ldflags "-X github.com/wsdbb72/MusicOps/native/core/internal/version.Version=${VERSION}" \
      -o /out/musicops ./cmd/musicops \
 && CGO_ENABLED=0 go build -trimpath -o /out/releasegate ./cmd/releasegate \
 && CGO_ENABLED=0 go build -trimpath \
      -ldflags "-X github.com/wsdbb72/MusicOps/native/core/internal/version.Version=${VERSION}" \
      -o /out/docker-smoke ./cmd/docker-smoke \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" \
      -o /out/apple-music-wrapper ./cmd/apple-music-wrapper

# Real Apple Music Wrapper v2 (glomatico/wrapper-v2 1.0.1, Unlicense),
# pinned to an exact commit. The source has no proprietary Apple libraries;
# the user supplies the authorized Apple Music APK at runtime through
# POST /api/applemusic/wrapper/apk, and the Go launcher stages the private
# rootfs after verifying every manifest/library hash against the pinned
# profile. Never bake the APK or extracted Apple libraries into the image.
FROM rust:1.85-bookworm AS wrapper-v2-rust
ARG WRAPPER_V2_COMMIT
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
RUN git init -q \
    && git remote add origin https://github.com/glomatico/wrapper-v2.git \
    && git fetch --depth 1 origin "${WRAPPER_V2_COMMIT}" \
    && git checkout -q FETCH_HEAD \
    && test "$(git rev-parse HEAD)" = "${WRAPPER_V2_COMMIT}" \
    && cargo build --release --locked --target x86_64-unknown-linux-gnu

FROM debian:bookworm AS wrapper-v2-native
ARG WRAPPER_V2_COMMIT
ENV DEBIAN_FRONTEND=noninteractive \
    ANDROID_NDK_HOME=/opt/android-ndk-r23b
RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential ca-certificates cmake curl git ninja-build patchelf python3 unzip \
    && rm -rf /var/lib/apt/lists/*
# Official Android NDK r23b with Google's published SHA-1 pin.
RUN curl --fail --location --retry 3 --output /tmp/android-ndk.zip \
      https://dl.google.com/android/repository/android-ndk-r23b-linux.zip \
    && echo 'f47ec4c4badd11e9f593a8450180884a927c330d  /tmp/android-ndk.zip' | sha1sum -c - \
    && unzip -q /tmp/android-ndk.zip -d /opt \
    && rm -f /tmp/android-ndk.zip
WORKDIR /src
RUN git init -q \
    && git remote add origin https://github.com/glomatico/wrapper-v2.git \
    && git fetch --depth 1 origin "${WRAPPER_V2_COMMIT}" \
    && git checkout -q FETCH_HEAD \
    && test "$(git rev-parse HEAD)" = "${WRAPPER_V2_COMMIT}"
# The native worker is compiled against NDK r23b's ABI-compatible libc++.
# Runtime rootfs staging still verifies and ships the APK's exact pinned
# libc++_shared.so; the profile pins used by the worker remain unchanged.
#
# NDK r23b's libc++_shared.so does not export the unwinder symbols, so clang
# would statically link libunwind.a into apple-music-worker. At runtime the
# worker loads the APK's libc++_shared.so, whose __gxx_personality_v0 then
# mixes with that static unwinder and crashes on C++ exceptions. Link a
# link-only shim that reserves the unwinder symbols, and patchelf folds its
# DT_NEEDED back into libc++_shared.so; the runtime libc++_shared.so in the
# staged rootfs provides the real unwinder. The shim must use a distinct
# SONAME during linking: two link inputs sharing libc++_shared.so's SONAME
# make lld skip the real C++ standard library, leaving operator new/std::
# symbols undefined.
RUN set -eu; \
    for f in _Unwind_Backtrace _Unwind_DeleteException _Unwind_FindEnclosingFunction \
      _Unwind_Find_FDE _Unwind_ForcedUnwind _Unwind_GetCFA _Unwind_GetDataRelBase \
      _Unwind_GetGR _Unwind_GetIP _Unwind_GetIPInfo _Unwind_GetLanguageSpecificData \
      _Unwind_GetRegionStart _Unwind_GetTextRelBase _Unwind_RaiseException \
      _Unwind_Resume _Unwind_Resume_or_Rethrow _Unwind_SetGR _Unwind_SetIP \
      __register_frame __register_frame_info __register_frame_info_bases \
      __register_frame_info_table __register_frame_info_table_bases \
      __register_frame_table __deregister_frame __deregister_frame_info \
      __deregister_frame_info_bases; do \
      printf 'void %s(void) {}\n' "$f"; \
    done > /tmp/worker_unwind_shim.c; \
    "$ANDROID_NDK_HOME/toolchains/llvm/prebuilt/linux-x86_64/bin/x86_64-linux-android21-clang" \
      -shared -fPIC -Wl,-soname,libworker_unwind_shim.so \
      -o /tmp/worker_unwind_shim.so /tmp/worker_unwind_shim.c
RUN sed -i 's/if(NOT APPLE_LIBCXX_HASH STREQUAL EXPECTED_LIBCXX)/if(FALSE)/' CMakeLists.txt \
    && sed -i 's#target_link_libraries(apple-music-worker PRIVATE worker_common dobby dl log)#target_link_libraries(apple-music-worker PRIVATE worker_common /tmp/worker_unwind_shim.so dobby dl log)#' CMakeLists.txt \
    && cmake -S . -B build/x86_64/android -G Ninja \
      -DCMAKE_TOOLCHAIN_FILE="$ANDROID_NDK_HOME/build/cmake/android.toolchain.cmake" \
      -DANDROID_ABI=x86_64 -DANDROID_PLATFORM=android-21 \
      -DANDROID_STL=c++_shared -DCMAKE_BUILD_TYPE=Release \
      -DAPPLE_LIBCXX="$ANDROID_NDK_HOME/toolchains/llvm/prebuilt/linux-x86_64/sysroot/usr/lib/x86_64-linux-android/libc++_shared.so" \
    && cmake --build build/x86_64/android --target apple-music-worker -j2 \
    && patchelf --remove-needed libworker_unwind_shim.so build/x86_64/android/apple-music-worker \
    && patchelf --remove-needed libc++_shared.so build/x86_64/android/apple-music-worker \
    && patchelf --add-needed libc++_shared.so build/x86_64/android/apple-music-worker \
    && readelf -d build/x86_64/android/apple-music-worker | grep -q 'NEEDED.*libc++_shared.so' \
    && ! readelf -sW build/x86_64/android/apple-music-worker | grep -q 'libunwind' \
    && ! readelf -sW build/x86_64/android/apple-music-worker | grep -Eq 'LOCAL[[:space:]]+.*_Unwind_Resume$' \
    && readelf --dyn-syms -W build/x86_64/android/apple-music-worker | grep -Eq 'UND[[:space:]]+_Unwind_' \
    && cmake -S . -B build/x86_64/host -G Ninja \
      -DCMAKE_BUILD_TYPE=Release -DWORKER_ARCH=x86_64 \
    && cmake --build build/x86_64/host -j2

FROM debian:bookworm-slim AS runtime
ARG VERSION
ARG REVISION
LABEL org.opencontainers.image.title="MusicOps" \
      org.opencontainers.image.source="https://github.com/wsdbb72/MusicOps" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${REVISION}"
ENV DEBIAN_FRONTEND=noninteractive
# chromium/chromedriver are runtime needs too: the engine output links
# /usr/bin/chromium (symlink) and carries a copy of /usr/bin/chromedriver,
# and FlareSolverr drives the distribution browser at runtime. ffmpeg /
# ffprobe serve the transcode executor (resolved via exec.LookPath).
# xvfb stays for the browser engine; tini is PID 1; openssl generates
# the first-boot web password in the entrypoint.
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates chromium chromium-driver ffmpeg fonts-noto-cjk \
    libcap2-bin openssl tini xvfb \
    && rm -rf /var/lib/apt/lists/*
# Bundle layout (the releasegate "docker" layout): core at the bundle
# root, engines at tools/services, licenses at the bundle root.
# releasegate and docker-smoke ship in the bundle so the release workflow
# can extract them from the tested image and run them on the host
# (docker-smoke drives the host docker CLI; it is not an in-container
# entrypoint). They are Go binaries, not Python.
COPY --from=build /out/musicops /opt/musicops/musicops
COPY --from=build /out/releasegate /opt/musicops/releasegate
COPY --from=build /out/docker-smoke /opt/musicops/docker-smoke
COPY --from=build /out/apple-music-wrapper /opt/musicops/apple-music-wrapper
# Real wrapper-v2 runtime (open-source binaries + public Android system files
# + pinned profile). No Apple Music APK or Apple proprietary library is baked
# into the image; the uploaded APK is verified and staged at runtime.
COPY --from=wrapper-v2-rust /src/target/x86_64-unknown-linux-gnu/release/wrapperd /opt/musicops/wrapper-v2/wrapperd
COPY --from=wrapper-v2-native /src/build/x86_64/android/apple-music-worker /opt/musicops/wrapper-v2/apple-music-worker
COPY --from=wrapper-v2-native /src/build/x86_64/host/worker-launch /opt/musicops/wrapper-v2/worker-launch
COPY --from=wrapper-v2-native /src/vendor/android-system/x86_64 /opt/musicops/wrapper-v2/vendor/android-system/x86_64
COPY --from=wrapper-v2-native /src/profiles/apple-music-1109-x86_64.json /opt/musicops/wrapper-v2/profiles/apple-music-1109-x86_64.json
COPY --from=wrapper-v2-native /src/THIRD_PARTY_NOTICES.md /opt/musicops/wrapper-v2/THIRD_PARTY_NOTICES.md
COPY --from=wrapper-v2-native /src/LICENSE /opt/musicops/wrapper-v2/LICENSE
COPY --from=build /engines/go-music-dl /opt/musicops/tools/services/go-music-dl
COPY --from=build /engines/flaresolverr /opt/musicops/tools/services/flaresolverr
COPY --from=build /engines/engines.json /opt/musicops/tools/services/engines.json
COPY --from=build /engines/licenses /opt/musicops/licenses
COPY LICENSE /opt/musicops/LICENSE
COPY packaging/THIRD-PARTY-NOTICES.md /opt/musicops/THIRD-PARTY-NOTICES.md
COPY docker/entrypoint.sh /opt/musicops/entrypoint.sh
COPY docker/apple-music-wrapperctl.sh /opt/musicops/apple-music-wrapperctl.sh
RUN chmod 0755 /opt/musicops/entrypoint.sh /opt/musicops/apple-music-wrapperctl.sh /opt/musicops/musicops /opt/musicops/releasegate /opt/musicops/docker-smoke /opt/musicops/apple-music-wrapper /opt/musicops/wrapper-v2/wrapperd /opt/musicops/wrapper-v2/apple-music-worker /opt/musicops/wrapper-v2/worker-launch \
 && useradd --create-home --uid 1000 musicops \
 && mkdir -p /config /media/music /media/MusicOps \
 && chown -R 1000:1000 /config /media /opt/musicops \
 && setcap cap_sys_admin,cap_sys_chroot+ep /opt/musicops/wrapper-v2/worker-launch
# Do not pre-create anything inside /config/profile/state/native: the data
# engine initializes that directory itself and rejects a non-empty directory
# without its owner marker as foreign. The wrapper APK subdirectory is created
# at runtime by the core after the store is open.
# PATH carries /opt/musicops so the HEALTHCHECK below resolves the
# `musicops` binary without the entrypoint, and /opt/musicops/tools so
# the core finds bundled tools via exec.LookPath.
ENV MUSICOPS_VAULT_KEY_FILE=/config/keys/vault.key \
    HOME=/config/home \
    XDG_DATA_HOME=/config/home/.local/share \
    MUSICOPS_WRAPPER_APK_PATH=/config/profile/state/native/applemusic-wrapper/apple-music.apk \
    MUSICOPS_WRAPPER_V2_DIR=/opt/musicops/wrapper-v2 \
    MUSICOPS_WRAPPER_V2_ARCH=x86_64 \
    MUSICOPS_WRAPPER_LISTEN=127.0.0.1:18080 \
    PATH="/opt/musicops:/opt/musicops/tools:${PATH}"
USER 1000:1000
WORKDIR /config
EXPOSE 8080
VOLUME ["/config", "/media"]
HEALTHCHECK --interval=30s --timeout=15s --start-period=600s --retries=3 \
  CMD ["musicops", "healthcheck", "--addr", "127.0.0.1:8080"]
ENTRYPOINT ["/usr/bin/tini", "-s", "--", "/opt/musicops/entrypoint.sh"]
