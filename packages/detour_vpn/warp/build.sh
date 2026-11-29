#!/usr/bin/env bash
# Builds the WARP helper for Android into ../android/src/main/jniLibs, where
# the app finds it as a native library. Needs Go and ANDROID_NDK_HOME.
set -euo pipefail
cd "$(dirname "$0")"
bin="${ANDROID_NDK_HOME:?set it to your NDK folder}/toolchains/llvm/prebuilt/linux-x86_64/bin"
out=../android/src/main/jniLibs

build() { # abi, GOARCH, compiler, extra environment
  mkdir -p "$out/$1"
  env CGO_ENABLED=1 GOOS=android GOARCH="$2" CC="$bin/$3" ${4:-} \
    go build -trimpath -buildvcs=false -ldflags='-s -w -extldflags=-Wl,-z,max-page-size=16384' -o "$out/$1/libdetourwarp.so" .
}
build arm64-v8a arm64 aarch64-linux-android26-clang
build armeabi-v7a arm armv7a-linux-androideabi26-clang GOARM=7
build x86_64 amd64 x86_64-linux-android26-clang
